package docs

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// 添付ファイルの種類の値。
const (
	KindImage = "image"
	KindText  = "text"
	KindOther = "other"
)

const (
	// attachmentsKey は添付のファイル名を JSON の配列で記録するフロントマターのキー。
	// フォルダの中身ではなくこの行を正とし、文書の置き換え1回で本文と添付が同時に切り替わるようにする。
	attachmentsKey = "attachments"
	// stagingPrefix は受け取り中の添付を置くフォルダの名前の先頭。validID に合わないので、要望のフォルダとは重ならない。
	stagingPrefix = ".tmp-"
	// maxNameBytes は保存するファイル名の長さの上限。ファイルシステムの上限(255)に、重なったときの番号を足す余裕を残す。
	maxNameBytes = 200
)

// ErrAttachmentNotFound は指定した添付が要望に無いときのエラー。
var ErrAttachmentNotFound = errors.New("attachment not found")

// Attachment は添付ファイル1件の情報。
type Attachment struct {
	// ID は要望の中で添付を指す識別子。保存したファイル名と同じ。
	ID   string `json:"id"`
	Name string `json:"name"`
	Size int64  `json:"size"`
	// Kind は KindImage、KindText、KindOther のどれか。拡張子ではなく中身から決める。
	Kind string `json:"kind"`
	// ContentType は中身を返すときの Content-Type。HTML や SVG もただのテキストにする。
	ContentType string `json:"-"`
	// Path は保存したファイルの絶対パス。同じ文書の添付は、その文書だけのフォルダに置く。
	Path string `json:"-"`
}

// NewStoreWithAttachments は、文書を dir に、その添付を attachments の中の「文書の ID」のフォルダに置く Store を返す。
func NewStoreWithAttachments(dir, attachments string) *Store {
	s := NewStore(dir)
	s.attachDir = attachments
	return s
}

// Staging は、受け取った添付を文書と結び付けるまで置いておく場所。使い終えたら Close で片付ける。
type Staging struct {
	root, dir string
	files     []stagedFile
}

type stagedFile struct{ name, path string }

// NewStaging は添付の受け取りを始める。フォルダは最初の Save で作る。
func (s *Store) NewStaging() *Staging { return &Staging{root: s.attachDir} }

// Save は r の中身を、name という名前の添付として受け取る。名前も中身も無いもの(未選択のファイル欄)は無視する。
func (st *Staging) Save(name string, r io.Reader) error {
	if st.root == "" {
		return errors.New("this store has no attachments")
	}
	if st.dir == "" {
		if err := os.MkdirAll(st.root, 0o755); err != nil {
			return err
		}
		dir, err := os.MkdirTemp(st.root, stagingPrefix+"*")
		if err != nil {
			return err
		}
		st.dir = dir
	}
	path := filepath.Join(st.dir, fmt.Sprint(len(st.files)))
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	n, err := io.Copy(f, r)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if name == "" && n == 0 {
		return nil
	}
	st.files = append(st.files, stagedFile{name: name, path: path})
	return nil
}

// Close は、文書に結び付けなかった添付を消す。
func (st *Staging) Close() {
	if st.dir == "" {
		return
	}
	if err := removeRetry(st.dir); err != nil {
		log.Printf("remove staging: %v", err)
	}
}

// placeFiles は st のファイルを文書 id の添付のフォルダに移し、付けた名前と、移したものを消す関数を返す。
// 失敗したら、移したものを消してからエラーを返す。
func (s *Store) placeFiles(id string, st *Staging) ([]string, func(), error) {
	if st == nil || len(st.files) == 0 {
		return nil, func() {}, nil
	}
	dir := filepath.Join(s.attachDir, id)
	var names []string
	undo := func() { s.removeFiles(id, names) }
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, nil, err
	}
	for _, f := range st.files {
		name, err := freeName(dir, cleanName(f.name))
		if err == nil {
			err = renameRetry(f.path, filepath.Join(dir, name))
		}
		if err != nil {
			undo()
			return nil, nil, err
		}
		names = append(names, name)
	}
	return names, undo, nil
}

// removeFiles は文書 id の添付 names を消し、フォルダが空になればフォルダも消す。
// 消せなくても文書からは外れているので、ログに残して CleanAttachments に任せる。
func (s *Store) removeFiles(id string, names []string) {
	if s.attachDir == "" {
		return
	}
	dir := filepath.Join(s.attachDir, id)
	for _, name := range names {
		if err := removeRetry(filepath.Join(dir, name)); err != nil {
			log.Printf("remove attachment: %v", err)
		}
	}
	os.Remove(dir) // 空でなければ失敗して残る
}

// removeAttachments は文書 id の添付のフォルダを消す。
func (s *Store) removeAttachments(id string) {
	if s.attachDir == "" {
		return
	}
	if err := removeRetry(filepath.Join(s.attachDir, id)); err != nil {
		log.Printf("remove attachments: %v", err)
	}
}

// CleanAttachments は、途中で終了したときなどに残った、どの文書にも結び付いていない添付を消す。
// 受け取り中のものも消すので、起動したときに1回だけ呼ぶ。
func (s *Store) CleanAttachments() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	entries, err := os.ReadDir(s.attachDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range entries {
		id := e.Name()
		if strings.HasPrefix(id, stagingPrefix) {
			errs = append(errs, removeRetry(filepath.Join(s.attachDir, id)))
			continue
		}
		if !e.IsDir() || !validID.MatchString(id) {
			continue
		}
		_, raw, err := s.readRaw(id)
		if errors.Is(err, ErrNotFound) {
			errs = append(errs, removeRetry(filepath.Join(s.attachDir, id)))
			continue
		}
		var names []string
		if err == nil {
			names, err = raw.attachments()
		}
		if err != nil { // 読めない文書の添付には触らない
			errs = append(errs, fmt.Errorf("%s: %w", id, err))
			continue
		}
		files, err := os.ReadDir(filepath.Join(s.attachDir, id))
		errs = append(errs, err)
		var stray []string
		for _, f := range files {
			if !slices.Contains(names, f.Name()) {
				stray = append(stray, f.Name())
			}
		}
		s.removeFiles(id, stray)
	}
	return errors.Join(errs...)
}

// OpenAttachment は文書 id の添付1件を開く。文書に記録した添付でなければ ErrAttachmentNotFound を返す。
func (s *Store) OpenAttachment(id, attachment string) (*os.File, Attachment, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	_, raw, err := s.readRaw(id)
	if err != nil {
		return nil, Attachment{}, err
	}
	names, err := raw.attachments()
	if err != nil {
		return nil, Attachment{}, err
	}
	if s.attachDir == "" || !slices.Contains(names, attachment) {
		return nil, Attachment{}, ErrAttachmentNotFound
	}
	return s.openFile(id, attachment)
}

// listAttachments は文書 raw に記録した添付の情報を、足した順に返す。ファイルが無くなっているものは除く。
func (s *Store) listAttachments(id string, raw document) ([]Attachment, error) {
	if s.attachDir == "" {
		return nil, nil
	}
	names, err := raw.attachments()
	if err != nil {
		return nil, err
	}
	list := []Attachment{}
	for _, name := range names {
		f, a, err := s.openFile(id, name)
		if errors.Is(err, ErrAttachmentNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		f.Close()
		list = append(list, a)
	}
	return list, nil
}

func (s *Store) openFile(id, name string) (*os.File, Attachment, error) {
	path, err := filepath.Abs(filepath.Join(s.attachDir, id, name))
	if err != nil {
		return nil, Attachment{}, err
	}
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, Attachment{}, ErrAttachmentNotFound
	}
	if err != nil {
		return nil, Attachment{}, err
	}
	a, err := describe(f, name)
	if err != nil {
		f.Close()
		return nil, Attachment{}, err
	}
	a.Path = path
	return f, a, nil
}

// describe は f の大きさと、先頭の中身から決めた種類を返す。f の位置は先頭に戻す。
func describe(f *os.File, name string) (Attachment, error) {
	info, err := f.Stat()
	if err != nil {
		return Attachment{}, err
	}
	head := make([]byte, 512)
	n, err := io.ReadFull(f, head)
	if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
		return Attachment{}, err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return Attachment{}, err
	}
	a := Attachment{ID: name, Name: name, Size: info.Size(), Kind: KindOther, ContentType: "application/octet-stream"}
	detected := http.DetectContentType(head[:n])
	if strings.HasPrefix(detected, "image/") { // SVG は画像と判定されず、テキストになる
		a.Kind, a.ContentType = KindImage, detected
	} else if strings.HasPrefix(detected, "text/") {
		a.Kind, a.ContentType = KindText, "text/plain"
		if _, params, ok := strings.Cut(detected, ";"); ok {
			a.ContentType += ";" + params
		}
	}
	return a, nil
}

// attachments はフロントマターに記録した添付のファイル名を返す。
func (d document) attachments() ([]string, error) {
	v := d.get(attachmentsKey)
	if v == "" {
		return nil, nil
	}
	var names []string
	if err := json.Unmarshal([]byte(v), &names); err != nil {
		return nil, fmt.Errorf("attachments: %w", err)
	}
	for _, name := range names {
		// 手で書き換えた文書からも、フォルダの外を指せないようにする。
		if safeName(name) != name {
			return nil, fmt.Errorf("attachments: invalid name %q", name)
		}
	}
	return names, nil
}

// attachmentsField は添付のファイル名 names を記録する行を返す。空なら値も空にする。
func attachmentsField(names []string) (Field, error) {
	f := Field{Key: attachmentsKey}
	if len(names) == 0 {
		return f, nil
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(names); err != nil {
		return f, err
	}
	f.Value = strings.TrimSpace(b.String())
	return f, nil
}

// reservedName は Windows でファイル名に使えないデバイス名。拡張子を付けても使えない。
var reservedName = regexp.MustCompile(`(?i)^(con|prn|aux|nul|conin\$|conout\$|(com|lpt)[0-9¹²³]) *(\.|$)`)

// safeName は、利用者が付けたファイル名 name を、フォルダの外を指さず Windows でも保存できる名前にする。
// もう一度かけても変わらない。
func safeName(name string) string {
	name = name[strings.LastIndexAny(name, `/\`)+1:]
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == utf8.RuneError || strings.ContainsRune(`<>:"|?*`, r) {
			return '_'
		}
		return r
	}, name)
	name = trimName(name)
	if name == "" {
		return "file"
	}
	if reservedName.MatchString(name) {
		name = "_" + name
	}
	return name
}

// trimName は前後の空白と末尾の「.」を除く。Windows は末尾の「.」と空白を落とすため。「.」や「..」は空になる。
func trimName(name string) string {
	return strings.TrimRightFunc(strings.TrimSpace(name), func(r rune) bool { return r == '.' || unicode.IsSpace(r) })
}

// cleanName は safeName に加えて、長すぎる名前を、拡張子を残して maxNameBytes までに切り詰める。
func cleanName(name string) string {
	name = safeName(name)
	if len(name) > maxNameBytes {
		stem, ext := splitExt(name)
		if len(ext) > 20 { // 拡張子ではなさそうなもの
			stem, ext = name, ""
		}
		n := maxNameBytes - len(ext)
		for !utf8.RuneStart(stem[n]) {
			n--
		}
		name = trimName(stem[:n] + ext)
	}
	return name
}

// splitExt は name を拡張子とその前に分ける。「.gitignore」のような名前は拡張子なしとみなす。
func splitExt(name string) (stem, ext string) {
	ext = filepath.Ext(name)
	if stem = strings.TrimSuffix(name, ext); stem == "" {
		return name, ""
	}
	return stem, ext
}

// freeName は dir の中で使われていない名前を返す。name が使われていれば、拡張子の前に -2、-3… を付ける。
func freeName(dir, name string) (string, error) {
	stem, ext := splitExt(name)
	for n := 1; ; n++ {
		if n > 1 {
			name = fmt.Sprintf("%s-%d%s", stem, n, ext)
		}
		// 大文字と小文字を区別しないかどうかは、ファイルシステムに任せる。
		if used, err := exists(filepath.Join(dir, name)); err != nil || !used {
			return name, err
		}
	}
}

func exists(path string) (bool, error) {
	_, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// removeRetry は path を中身ごと消す。renameRetry と同じ理由で、失敗したら少し待って何度かやり直す。
func removeRetry(path string) error {
	var err error
	for i := 0; i < 10; i++ {
		if err = os.RemoveAll(path); err == nil {
			return nil
		}
		time.Sleep(20 * time.Millisecond)
	}
	return err
}
