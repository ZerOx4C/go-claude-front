// Package requests は要望を1件1ファイルの Markdown 文書として保存し、読み出す。
// サブエージェントがファイルをそのまま読めるよう、DB は使わない。
package requests

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"go-claude-front/internal/slug"
)

// StatusOpen は追加したばかりの要望のステータス。
const StatusOpen = "open"

// ErrEmptyTitle は名前が空白だけの要望を追加しようとしたときのエラー。
var ErrEmptyTitle = errors.New("title is empty")

// Request は要望1件の見出し情報。本文は一覧に要らないので持たない。
type Request struct {
	// ID はファイル名から拡張子を除いたもの(例: 20261215-094500-add-login-rate-limit)。
	ID      string `json:"id"`
	Title   string `json:"title"`
	Status  string `json:"status"`
	Created string `json:"created"`
}

// Store は dir 直下の *.md を要望として扱う。
type Store struct {
	dir   string
	slugs slug.Generator
	mu    sync.Mutex // 同じ秒に同じ slug の追加が重なったときのファイル名の決定を直列にする
	now   func() time.Time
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
		meta, err := readFrontMatter(filepath.Join(s.dir, e.Name()))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", e.Name(), err)
		}
		id := strings.TrimSuffix(e.Name(), ".md")
		title := meta["title"]
		if title == "" {
			title = id // title の無い文書(手で置いたものなど)はファイル名で出す
		}
		list = append(list, Request{ID: id, Title: title, Status: meta["status"], Created: meta["created"]})
	}
	// ファイル名は作成日時で始まるので、名前の逆順が新しい順になる。
	sort.Slice(list, func(i, j int) bool { return list[i].ID > list[j].ID })
	return list, nil
}

// Add は要望を open で保存し、保存したものを返す。
// ファイル名は「作成日時-slug.md」にする。同じ名前があれば slug の後ろに -2、-3… を付ける。
func (s *Store) Add(ctx context.Context, title, body string) (Request, error) {
	title = strings.Join(strings.Fields(title), " ") // 1行に収め、前後の空白を除く
	if title == "" {
		return Request{}, ErrEmptyTitle
	}
	body = strings.TrimSpace(strings.ReplaceAll(body, "\r\n", "\n"))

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
	content := fmt.Sprintf("---\ntitle: %s\ncreated: %s\nstatus: %s\n---\n", r.Title, r.Created, r.Status)
	if body != "" {
		content += "\n" + body + "\n"
	}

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

// readFrontMatter は文書の先頭の「---」で囲まれた「key: value」の行を読む。無ければ空を返す。
func readFrontMatter(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	meta := map[string]string{}
	sc := bufio.NewScanner(f)
	if !sc.Scan() || strings.TrimSpace(sc.Text()) != "---" {
		return meta, sc.Err()
	}
	for sc.Scan() {
		line := sc.Text()
		if strings.TrimSpace(line) == "---" {
			break
		}
		if k, v, ok := strings.Cut(line, ":"); ok {
			meta[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	return meta, sc.Err()
}
