// Package docs は要望やタスクを1件1ファイルの Markdown 文書として保存し、読み出す。
// サブエージェントがファイルをそのまま読めるよう、DB は使わない。
package docs

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"go-claude-front/internal/slug"
)

// 文書の status の値。
const (
	// StatusOpen は未着手。追加したばかりの文書はこの状態になり、この状態と StatusFailed の間だけ編集・削除できる。
	StatusOpen = "open"
	// StatusTasking は要望をタスクに分けている最中。
	StatusTasking = "tasking"
	// StatusReview は承認待ち。要望をタスクに分け終え、利用者の承認か修正指示を待っている。そのタスクもこの状態になる。
	StatusReview = "review"
	// StatusTasked は要望のタスクが承認された状態。
	StatusTasked = "tasked"
	// StatusWorking はタスクの作業中。
	StatusWorking = "working"
	// StatusInterrupted はタスクの作業の中断。作業中(または回答がそろって再開を待つ質問中)のまま止まったタスクを、起動したときにこの状態にする。
	// 再生モードのあいだか、利用者が再開したときに、作業の続きから進める。
	StatusInterrupted = "interrupted"
	// StatusAsking は質問中。タスク化や作業の途中で質問を記録し、利用者の回答を待っている。
	StatusAsking = "asking"
	// StatusDone は完了。タスクは作業を終えた状態、要望はすべてのタスクが完了した状態。
	StatusDone = "done"
	// StatusFailed はタスク化や作業に失敗した状態。理由は Item.Error に入る。利用者がやり直すまで始めない。
	StatusFailed = "failed"
	// StatusArchived はアーカイブ済み。完了したものを普段の一覧から外した状態で、ほかの状態には戻さない。
	StatusArchived = "archived"
)

// Finished は status が作業を終えた状態(完了かアーカイブ済み)なら true を返す。
// 依存先や要望の完了を判定するときは、どちらも同じに扱う。
func Finished(status string) bool {
	return status == StatusDone || status == StatusArchived
}

// タスクの難度の値。
const (
	DifficultyStandard = "standard"
	DifficultyHard     = "hard"
)

var (
	// ErrEmptyTitle は名前が空白だけの文書を追加・編集しようとしたときのエラー。
	ErrEmptyTitle = errors.New("title is empty")
	// ErrNotFound は指定した ID の文書が無いときのエラー。
	ErrNotFound = errors.New("not found")
	// ErrNotOpen は、始めたあとの文書を書き換えたり消したりしようとしたときのエラー。
	ErrNotOpen = errors.New("not open")
	// ErrNotAsking は質問中(asking)でない文書に回答しようとしたときのエラー。
	ErrNotAsking = errors.New("not asking")
	// ErrStatusChanged は SetStatus で、文書のステータスが想定と違っていたときのエラー。
	ErrStatusChanged = errors.New("status changed")
	// ErrInvalidRepo は、フロントマターに記録できない対象リポジトリの名前を渡したときのエラー。
	ErrInvalidRepo = errors.New("invalid repository name")
)

// validID は ID に使える文字。パスの区切りや「..」で dir の外を指せないようにする。
var validID = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z._-]*$`)

// Item は文書1件の見出し情報。本文は一覧に要らないので持たない。
type Item struct {
	// ID はファイル名から拡張子を除いたもの(例: 20261215-094500-add-login-rate-limit)。
	ID      string `json:"id"`
	Title   string `json:"title"`
	Status  string `json:"status"`
	Created string `json:"created"`
	// Request はタスクの元になった要望の ID(フロントマターの request)。要望の文書では空。
	Request string `json:"request,omitempty"`
	// Depends はタスクが依存するタスクの ID(フロントマターの depends)。依存先がすべて完了するまで作業を始めない。
	Depends []string `json:"depends,omitempty"`
	// Repos は対象リポジトリの名前(フロントマターの repos)。要望には複数、タスクには1つだけ記録する。
	Repos []string `json:"repos,omitempty"`
	// Difficulty はタスクの難度。DifficultyStandard か DifficultyHard。要望の文書では空。
	Difficulty string `json:"difficulty,omitempty"`
	// Error は失敗した理由(フロントマターの error)。失敗(failed)でなければ空。
	Error string `json:"error,omitempty"`
}

// Editable は編集・削除できる状態(未着手か失敗)なら true を返す。
func (it Item) Editable() bool {
	return it.Status == StatusOpen || it.Status == StatusFailed
}

// Deletable は削除できる状態なら true を返す。編集できるもののほか、承認待ちの要望・タスク、質問中の要望、中断のタスクも消せる。
// 中断は、失敗と同じく作業が止まっているので消せる。質問中の要望は回答を待って止まっているので消せる。
// 要望を消すときは、呼ぶ側がそのタスクも消す。質問中のタスクは作業の途中なので消せない。
func (it Item) Deletable() bool {
	return it.Editable() || it.Status == StatusInterrupted || it.Status == StatusReview ||
		it.Status == StatusAsking && it.Request == ""
}

// Detail は文書1件の見出し情報と本文。
type Detail struct {
	Item
	Body string `json:"body"`
	// Questions は文書に記録した質問。回答済みのものも含む。
	Questions []Question `json:"questions"`
	// Revisions は要望に出した修正指示。古い順。タスクごとの書きかけも含む。
	Revisions []Revision `json:"revisions,omitempty"`
	// Reports はタスクの作業の記録。古い順。
	Reports []Report `json:"reports,omitempty"`
	// Attachments は要望の添付ファイル。足した順。添付を扱わない Store(タスク)では nil。
	Attachments []Attachment `json:"attachments,omitzero"`
	// Session は Claude との会話の ID(フロントマターの session)。タスク化や実装を続きから始めるのに使う。
	Session string `json:"-"`
	// Checkpoint はタスクの作業をどこまで終えたか(フロントマターの checkpoint)。中身は作業をする側が決める。
	Checkpoint string `json:"-"`
}

// Store は dir 直下の *.md を文書として扱う。
type Store struct {
	dir string
	// attachDir は添付を文書ごとのフォルダに分けて置くフォルダ。空なら添付を扱わない。
	attachDir string
	// mu はこのプロセスの中での読み書きを守る。書き換えは Lock で直列にし、同じ秒に同じ slug の追加が
	// 重なったときのファイル名の決定と、ステータスの確認から書き換えまでに割り込ませない。
	// 読み出しは RLock にする。Windows では読んでいる最中のファイルを置き換えられないため。
	mu  sync.RWMutex
	now func() time.Time
}

// NewStore は dir に文書を置く Store を返す。dir は最初の追加のときに作る。
func NewStore(dir string) *Store {
	return &Store{dir: dir, now: time.Now}
}

// List は文書を新しい順に返す。フォルダが無ければ空を返す。
func (s *Store) List() ([]Item, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	entries, err := os.ReadDir(s.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return []Item{}, nil
	}
	if err != nil {
		return nil, err
	}
	list := []Item{}
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".md" {
			continue
		}
		id := strings.TrimSuffix(e.Name(), ".md")
		d, err := s.read(id)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", e.Name(), err)
		}
		list = append(list, d.Item)
	}
	// ファイル名は作成日時で始まるので、名前の逆順が新しい順になる。
	sort.Slice(list, func(i, j int) bool { return list[i].ID > list[j].ID })
	return list, nil
}

// Field はフロントマターの1行。
type Field struct{ Key, Value string }

// ReposField は対象リポジトリ repos を記録する行を返す。repos が空なら値も空にし、行を残さない。
func ReposField(repos ...string) Field {
	if len(repos) == 0 {
		return Field{Key: "repos"}
	}
	return Field{Key: "repos", Value: formatList(repos)}
}

// CleanRepos は外から受け取った対象リポジトリの名前を、記録できる形にする。前後の空白を除き、空と重複は捨てる。
// 改行などの制御文字か、一覧の区切りの「,」を含む名前があれば ErrInvalidRepo を返す。
func CleanRepos(repos []string) ([]string, error) {
	var list []string
	for _, r := range repos {
		if strings.ContainsFunc(r, func(c rune) bool { return c == ',' || unicode.IsControl(c) }) {
			return nil, fmt.Errorf("%w: %q", ErrInvalidRepo, r)
		}
		if r = strings.TrimSpace(r); r != "" && !slices.Contains(list, r) {
			list = append(list, r)
		}
	}
	return list, nil
}

// Add は文書を open で保存し、保存したものを返す。書き方は Propose と同じ。
func (s *Store) Add(title, slug, body string, extra ...Field) (Item, error) {
	return s.add(StatusOpen, title, slug, body, extra, nil)
}

// AddWithFiles は、st に受け取った添付を付けて文書を open で保存する。失敗したら、文書も添付も残さない。
// extra の扱いは Propose と同じ。
func (s *Store) AddWithFiles(title, slug, body string, st *Staging, extra ...Field) (Item, error) {
	return s.add(StatusOpen, title, slug, body, extra, st)
}

// Propose は文書を review(承認待ち)で保存し、保存したものを返す。extra はフロントマターの status の後ろに足す行。値が空のものは足さない。
// ファイル名は「作成日時-slug.md」にする。slug は slug.Normalize で形をそろえ、使える文字が無ければエラーにする。
// 同じ名前があれば slug の後ろに -2、-3… を付ける。
func (s *Store) Propose(title, slug, body string, extra ...Field) (Item, error) {
	return s.add(StatusReview, title, slug, body, extra, nil)
}

func (s *Store) add(status, title, rawSlug, body string, extra []Field, st *Staging) (Item, error) {
	title, body, err := cleanInput(title, body)
	if err != nil {
		return Item{}, err
	}

	sl, err := slug.Normalize(rawSlug)
	if err != nil {
		return Item{}, fmt.Errorf("slug %q: %w", rawSlug, err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return Item{}, err
	}
	t := s.now()
	r := Item{Title: title, Status: status, Created: t.Format("2006-01-02 15:04")}
	front := []string{"title: " + r.Title, "created: " + r.Created, "status: " + r.Status}
	for _, f := range extra {
		if f.Value != "" {
			front = append(front, f.Key+": "+f.Value)
		}
	}
	r.Request = document{front: front}.get("request")
	r.Repos = parseList(document{front: front}.get("repos"))
	r.Difficulty = document{front: front}.get("difficulty")

	base := t.Format("20060102-150405") + "-" + sl
	for n := 1; ; n++ {
		r.ID = base
		if n > 1 {
			r.ID = fmt.Sprintf("%s-%d", base, n)
		}
		used, err := s.used(r.ID)
		if err != nil {
			return Item{}, err
		}
		if !used {
			break
		}
	}

	// 添付を置き終えてから文書を作り、添付の欠けた文書ができないようにする。
	names, undo, err := s.placeFiles(r.ID, st)
	if err != nil {
		return Item{}, err
	}
	field, err := attachmentsField(names)
	if err == nil {
		doc := document{front: front, body: body}
		if field.Value != "" {
			doc.setField(field)
		}
		err = s.create(r.ID, doc)
	}
	if err != nil {
		undo()
		return Item{}, err
	}
	return r, nil
}

// used は、ID が id の文書か、その添付のフォルダ(消し残したもの)があれば true を返す。
func (s *Store) used(id string) (bool, error) {
	if ok, err := exists(s.path(id)); ok || err != nil || s.attachDir == "" {
		return ok, err
	}
	return exists(filepath.Join(s.attachDir, id))
}

// create は文書のファイルを新しく作る。書き終えられなければ消す。
func (s *Store) create(id string, d document) error {
	content, err := d.String()
	if err != nil {
		return err
	}
	f, err := os.OpenFile(s.path(id), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	_, err = f.WriteString(content)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(f.Name())
	}
	return err
}

// Get は文書1件を本文付きで返す。
func (s *Store) Get(id string) (Detail, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	d, raw, err := s.readRaw(id)
	if err != nil {
		return Detail{}, err
	}
	if d.Attachments, err = s.listAttachments(id, raw); err != nil {
		return Detail{}, err
	}
	return d, nil
}

// Update は未着手か失敗した文書の名前と本文を書き換え、書き換えたものを返す。
// ファイル名と、名前以外のフロントマター(created、status など)はそのまま残す。
func (s *Store) Update(id, title, body string) (Detail, error) {
	return s.UpdateWithFiles(id, title, body, nil, nil)
}

// UpdateWithFiles は Update に加えて、添付のうち ID が remove のものを消し、st に受け取ったものを足す。
// remove に無い添付が1件でもあれば ErrAttachmentNotFound を返す。失敗したら、本文も添付も変えない。
// fields に渡したフロントマターの行は書き換える。値が空のものは行を消す。
func (s *Store) UpdateWithFiles(id, title, body string, remove []string, st *Staging, fields ...Field) (Detail, error) {
	title, body, err := cleanInput(title, body)
	if err != nil {
		return Detail{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	d, raw, err := s.readEditable(id)
	if err != nil {
		return Detail{}, err
	}
	current, err := raw.attachments()
	if err != nil {
		return Detail{}, err
	}
	for _, name := range remove {
		if !slices.Contains(current, name) {
			return Detail{}, ErrAttachmentNotFound
		}
	}
	names := slices.DeleteFunc(current, func(name string) bool { return slices.Contains(remove, name) })
	added, undo, err := s.placeFiles(id, st)
	if err != nil {
		return Detail{}, err
	}
	raw.set("title", title)
	raw.body = body
	for _, f := range fields {
		raw.setField(f)
	}
	field, err := attachmentsField(append(names, added...))
	if err == nil {
		raw.setField(field)
		err = s.write(id, raw)
	}
	if err != nil {
		undo()
		return Detail{}, err
	}
	// 文書から外し終えてから消す。先に消すと、書き換えに失敗したときに添付だけ失われる。
	if len(remove) > 0 {
		s.removeFiles(id, remove)
	}
	d.Title, d.Body, d.Repos = title, body, parseList(raw.get("repos"))
	if d.Attachments, err = s.listAttachments(id, raw); err != nil {
		return Detail{}, err
	}
	return d, nil
}

// Delete は文書のファイルと添付を消す。Deletable でなければ ErrNotOpen を返す。
func (s *Store) Delete(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, _, err := s.readRaw(id)
	if err != nil {
		return err
	}
	if !d.Deletable() {
		return ErrNotOpen
	}
	if err := os.Remove(s.path(id)); err != nil {
		return err
	}
	s.removeAttachments(id)
	return nil
}

// SetStatus は文書のステータスが from のときだけ to に書き換える。失敗した理由が残っていれば消す。
// from と違えば ErrStatusChanged を返す(その間に削除・編集・ほかの処理が入った場合)。
func (s *Store) SetStatus(id, from, to string) error {
	return s.setStatus(id, from, to, "")
}

// Fail は処理の失敗を記録する。文書のステータスが from のときだけ to にし、理由 reason を1行にして記録する。
// from と違えば ErrStatusChanged を返す。
func (s *Store) Fail(id, from, to, reason string) error {
	return s.setStatus(id, from, to, strings.Join(strings.Fields(reason), " "))
}

func (s *Store) setStatus(id, from, to, reason string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, raw, err := s.readRaw(id)
	if err != nil {
		return err
	}
	if d.Status != from {
		return ErrStatusChanged
	}
	raw.set("status", to)
	raw.setField(Field{Key: "error", Value: reason})
	return s.write(id, raw)
}

// SetDepends は承認待ちか未着手の文書の依存先を deps にする。deps が空なら depends の行を消す。
// 作業を始めたあとの文書は書き換えず、ErrNotOpen を返す。
func (s *Store) SetDepends(id string, deps []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, raw, err := s.readRaw(id)
	if err != nil {
		return err
	}
	if d.Status != StatusOpen && d.Status != StatusReview {
		return ErrNotOpen
	}
	raw.setList("depends", deps)
	return s.write(id, raw)
}

// SetRepos は文書の対象リポジトリを repos にする。repos が空なら repos の行を消す。
// 対象リポジトリはタスク化の中で決めるので、未着手でない文書も書き換える。
func (s *Store) SetRepos(id string, repos []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, raw, err := s.readRaw(id)
	if err != nil {
		return err
	}
	raw.setList("repos", repos)
	return s.write(id, raw)
}

// SetSession は文書に Claude との会話の ID を記録する。空なら session の行を消す。
func (s *Store) SetSession(id, session string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, raw, err := s.readRaw(id)
	if err != nil {
		return err
	}
	raw.setField(Field{Key: "session", Value: session})
	return s.write(id, raw)
}

// AskQuestions は文書のステータスが from のときだけ、質問 qs を記録して asking にする。
// それまでの質問は残し、後ろに足す。from と違えば ErrStatusChanged を返す。
func (s *Store) AskQuestions(id, from string, qs []Question) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, raw, err := s.readRaw(id)
	if err != nil {
		return err
	}
	if d.Status != from {
		return ErrStatusChanged
	}
	raw.questions = append(raw.questions, qs...)
	raw.set("status", StatusAsking)
	return s.write(id, raw)
}

// Answer は質問中の文書の質問に回答を記録し、すべての質問が回答済みになったかを返す。
// answers のキーは質問の番号(0から)。回答済みの質問には答え直せない。
// 1件でも正しくない回答があれば、何も記録せずにエラーを返す。
// すべて回答済みになってもステータスは asking のまま。再開は呼び出し側が SetStatus で行う。
func (s *Store) Answer(id string, answers map[int]Answer) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, raw, err := s.readRaw(id)
	if err != nil {
		return false, err
	}
	if d.Status != StatusAsking {
		return false, ErrNotAsking
	}
	for i, a := range answers {
		if i < 0 || i >= len(raw.questions) {
			return false, fmt.Errorf("%w: 質問 %d はありません", ErrInvalidAnswer, i)
		}
		q := raw.questions[i]
		if q.Answer != nil {
			return false, fmt.Errorf("%w: 質問 %d は回答済みです", ErrInvalidAnswer, i)
		}
		a.Text = strings.TrimSpace(strings.ReplaceAll(a.Text, "\r\n", "\n"))
		if err := q.validate(a); err != nil {
			return false, err
		}
		raw.questions[i].Answer = &a
	}
	if err := s.write(id, raw); err != nil {
		return false, err
	}
	return AllAnswered(raw.questions), nil
}

func (s *Store) write(id string, d document) error {
	content, err := d.String()
	if err != nil {
		return err
	}
	return writeFileReplace(s.path(id), content)
}

func (s *Store) path(id string) string {
	return filepath.Join(s.dir, id+".md")
}

// read は文書1件を読む。
func (s *Store) read(id string) (Detail, error) {
	d, _, err := s.readRaw(id)
	return d, err
}

// readEditable は文書1件を読み、編集・削除できなければ ErrNotOpen を返す。
func (s *Store) readEditable(id string) (Detail, document, error) {
	d, raw, err := s.readRaw(id)
	if err != nil {
		return Detail{}, document{}, err
	}
	if !d.Editable() {
		return Detail{}, document{}, ErrNotOpen
	}
	return d, raw, nil
}

func (s *Store) readRaw(id string) (Detail, document, error) {
	if !validID.MatchString(id) {
		return Detail{}, document{}, ErrNotFound
	}
	data, err := os.ReadFile(s.path(id))
	if errors.Is(err, fs.ErrNotExist) {
		return Detail{}, document{}, ErrNotFound
	}
	if err != nil {
		return Detail{}, document{}, err
	}
	raw, err := parseDocument(string(data))
	if err != nil {
		return Detail{}, document{}, err
	}
	title := raw.get("title")
	if title == "" {
		title = id // title の無い文書(手で置いたものなど)はファイル名で出す
	}
	return Detail{
		Item: Item{ID: id, Title: title, Status: raw.get("status"), Created: raw.get("created"),
			Request: raw.get("request"), Depends: parseList(raw.get("depends")),
			Repos: parseList(raw.get("repos")), Error: raw.get("error"), Difficulty: raw.get("difficulty")},
		Body:       raw.body,
		Questions:  raw.questions,
		Revisions:  raw.revisions,
		Reports:    raw.reports,
		Session:    raw.get("session"),
		Checkpoint: raw.get("checkpoint"),
	}, raw, nil
}

// cleanInput は名前を1行にして前後の空白を除き、本文の改行を LF にそろえて前後の空白を除く。
func cleanInput(title, body string) (string, string, error) {
	title = strings.Join(strings.Fields(title), " ")
	if title == "" {
		return "", "", ErrEmptyTitle
	}
	return title, strings.TrimSpace(strings.ReplaceAll(body, "\r\n", "\n")), nil
}

// writeFileReplace は path の中身を content に置き換える。
// 一時ファイルに書いてから置き換え、途中で失敗しても元の文書が半端に残らないようにする。
func writeFileReplace(path, content string) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	if _, err := tmp.WriteString(content); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	if err := renameRetry(tmp.Name(), path); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return nil
}

// renameRetry は os.Rename を、失敗したら少し待って何度かやり直す。
// Windows では、ほかのプロセス(文書を読むサブエージェントなど)が開いているファイルを置き換えられず、
// Access is denied になる。読み終わるのを待てば置き換えられる。
func renameRetry(from, to string) error {
	var err error
	for i := 0; i < 10; i++ {
		if err = os.Rename(from, to); err == nil {
			return nil
		}
		time.Sleep(20 * time.Millisecond)
	}
	return err
}

// WriteFile は path の中身を data に置き換える。文書と同じく、一時ファイルに書いてから置き換える。
func WriteFile(path string, data []byte) error {
	return writeFileReplace(path, string(data))
}
