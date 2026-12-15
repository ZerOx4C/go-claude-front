// Package requests は要望を1件1ファイルの Markdown 文書として保存し、読み出す。
// サブエージェントがファイルをそのまま読めるよう、DB は使わない。
package requests

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"go-claude-front/internal/slug"
)

// StatusOpen は追加したばかりの要望のステータス。
const StatusOpen = "open"

var (
	// ErrEmptyTitle は名前が空白だけの要望を追加・編集しようとしたときのエラー。
	ErrEmptyTitle = errors.New("title is empty")
	// ErrNotFound は指定した ID の要望が無いときのエラー。
	ErrNotFound = errors.New("request not found")
	// ErrNotOpen は未着手(open)でない要望を編集・削除しようとしたときのエラー。
	ErrNotOpen = errors.New("request is not open")
)

// validID は ID に使える文字。パスの区切りや「..」で dir の外を指せないようにする。
var validID = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z._-]*$`)

// Request は要望1件の見出し情報。本文は一覧に要らないので持たない。
type Request struct {
	// ID はファイル名から拡張子を除いたもの(例: 20261215-094500-add-login-rate-limit)。
	ID      string `json:"id"`
	Title   string `json:"title"`
	Status  string `json:"status"`
	Created string `json:"created"`
}

// Detail は要望1件の見出し情報と本文。
type Detail struct {
	Request
	Body string `json:"body"`
}

// Store は dir 直下の *.md を要望として扱う。
type Store struct {
	dir   string
	slugs slug.Generator
	// mu はファイルの書き換えを直列にする。同じ秒に同じ slug の追加が重なったときのファイル名の決定と、
	// 編集・削除の前のステータスの確認から書き換えまでを、このプロセスの中で割り込ませない。
	mu  sync.Mutex
	now func() time.Time
}

// NewStore は dir に要望を置く Store を返す。dir は最初の追加のときに作る。
// ファイル名に入れる slug は slugs で作る。
func NewStore(dir string, slugs slug.Generator) *Store {
	return &Store{dir: dir, slugs: slugs, now: time.Now}
}

// List は要望を新しい順に返す。フォルダが無ければ空を返す。
func (s *Store) List() ([]Request, error) {
	entries, err := os.ReadDir(s.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return []Request{}, nil
	}
	if err != nil {
		return nil, err
	}
	list := []Request{}
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".md" {
			continue
		}
		id := strings.TrimSuffix(e.Name(), ".md")
		d, err := s.read(id)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", e.Name(), err)
		}
		list = append(list, d.Request)
	}
	// ファイル名は作成日時で始まるので、名前の逆順が新しい順になる。
	sort.Slice(list, func(i, j int) bool { return list[i].ID > list[j].ID })
	return list, nil
}

// Add は要望を open で保存し、保存したものを返す。
// ファイル名は「作成日時-slug.md」にする。同じ名前があれば slug の後ろに -2、-3… を付ける。
func (s *Store) Add(ctx context.Context, title, body string) (Request, error) {
	title, body, err := cleanInput(title, body)
	if err != nil {
		return Request{}, err
	}

	// slug の取得は時間がかかりうるので、ロックの外で行う。
	raw, err := s.slugs.Generate(ctx, title, body)
	if err != nil {
		return Request{}, fmt.Errorf("generate slug: %w", err)
	}
	sl, err := slug.Normalize(raw)
	if err != nil {
		return Request{}, fmt.Errorf("generate slug %q: %w", raw, err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return Request{}, err
	}
	t := s.now()
	r := Request{Title: title, Status: StatusOpen, Created: t.Format("2006-01-02 15:04")}
	content := doc{
		front: []string{"title: " + r.Title, "created: " + r.Created, "status: " + r.Status},
		body:  body,
	}.String()

	base := t.Format("20060102-150405") + "-" + sl
	for n := 1; ; n++ {
		r.ID = base
		if n > 1 {
			r.ID = fmt.Sprintf("%s-%d", base, n)
		}
		f, err := os.OpenFile(filepath.Join(s.dir, r.ID+".md"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return Request{}, err
		}
		if _, err := f.WriteString(content); err != nil {
			f.Close()
			return Request{}, err
		}
		return r, f.Close()
	}
}

// Get は要望1件を本文付きで返す。
func (s *Store) Get(id string) (Detail, error) {
	return s.read(id)
}

// Update は未着手の要望の名前と本文を書き換え、書き換えたものを返す。
// ファイル名と、名前以外のフロントマター(created、status など)はそのまま残す。
func (s *Store) Update(id, title, body string) (Detail, error) {
	title, body, err := cleanInput(title, body)
	if err != nil {
		return Detail{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	d, raw, err := s.readOpen(id)
	if err != nil {
		return Detail{}, err
	}
	raw.set("title", title)
	raw.body = body
	if err := writeFileReplace(s.path(id), raw.String()); err != nil {
		return Detail{}, err
	}
	d.Title, d.Body = title, body
	return d, nil
}

// Delete は未着手の要望のファイルを消す。
func (s *Store) Delete(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, _, err := s.readOpen(id); err != nil {
		return err
	}
	return os.Remove(s.path(id))
}

func (s *Store) path(id string) string {
	return filepath.Join(s.dir, id+".md")
}

// read は要望1件を読む。
func (s *Store) read(id string) (Detail, error) {
	d, _, err := s.readRaw(id)
	return d, err
}

// readOpen は要望1件を読み、未着手でなければ ErrNotOpen を返す。
func (s *Store) readOpen(id string) (Detail, doc, error) {
	d, raw, err := s.readRaw(id)
	if err != nil {
		return Detail{}, doc{}, err
	}
	if d.Status != StatusOpen {
		return Detail{}, doc{}, ErrNotOpen
	}
	return d, raw, nil
}

func (s *Store) readRaw(id string) (Detail, doc, error) {
	if !validID.MatchString(id) {
		return Detail{}, doc{}, ErrNotFound
	}
	data, err := os.ReadFile(s.path(id))
	if errors.Is(err, fs.ErrNotExist) {
		return Detail{}, doc{}, ErrNotFound
	}
	if err != nil {
		return Detail{}, doc{}, err
	}
	raw := parseDoc(string(data))
	title := raw.get("title")
	if title == "" {
		title = id // title の無い文書(手で置いたものなど)はファイル名で出す
	}
	return Detail{
		Request: Request{ID: id, Title: title, Status: raw.get("status"), Created: raw.get("created")},
		Body:    raw.body,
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
	if err := os.Rename(tmp.Name(), path); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return nil
}
