// Package tasking は要望をタスクに分ける処理を、要望の追加とは別に裏で進める。
package tasking

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"go-claude-front/internal/docs"
)

// Draft は作るタスク1件の名前と本文。
type Draft struct {
	Title string
	Body  string
}

// Breakdowner は要望をタスクの案に分ける。
// 将来は Claude に問い合わせる実装に差し替える。
type Breakdowner interface {
	Breakdown(ctx context.Context, request docs.Detail) ([]Draft, error)
}

// Dummy は Delay だけ待ってから、要望と同じ名前と本文のタスクを1件返す仮の Breakdowner。
// Claude との連携ができるまで使う。
type Dummy struct {
	Delay time.Duration
}

// Breakdown は Delay だけ待ち、要望と同じ名前と本文の案を1件返す。
func (d Dummy) Breakdown(ctx context.Context, request docs.Detail) ([]Draft, error) {
	select {
	case <-time.After(d.Delay):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return []Draft{{Title: request.Title, Body: request.Body}}, nil
}

// Runner は要望のタスク化を1件ずつ別の goroutine で進める。
// 要望のステータスは open → tasking → tasked と移る。
type Runner struct {
	ctx      context.Context
	requests *docs.Store
	tasks    *docs.Store
	b        Breakdowner
	done     func(id string) // テスト用。1件の処理が終わったら呼ぶ
}

// NewRunner は Runner を返す。ctx が終わると進行中のタスク化をやめる(要望は tasking のまま残り、次の起動の Resume で続ける)。
func NewRunner(ctx context.Context, requests, tasks *docs.Store, b Breakdowner) *Runner {
	return &Runner{ctx: ctx, requests: requests, tasks: tasks, b: b, done: func(string) {}}
}

// Start は未着手の要望 id を tasking にしてからタスク化を始める。
// tasking にするところまでは済ませてから戻り、タスク化そのものの終わりは待たない。
// 戻ったあとに要望を読めば、必ず tasking 以降の状態になっている。
func (r *Runner) Start(id string) error {
	if err := r.requests.SetStatus(id, docs.StatusOpen, docs.StatusTasking); err != nil {
		return err
	}
	go func() {
		defer r.done(id)
		r.run(id)
	}()
	return nil
}

// Resume は tasking のまま残っている要望(前回の終了でタスク化が途中で止まったもの)のタスク化を続ける。
func (r *Runner) Resume() error {
	list, err := r.requests.List()
	if err != nil {
		return err
	}
	for _, it := range list {
		if it.Status == docs.StatusTasking {
			go func() {
				defer r.done(it.ID)
				r.run(it.ID)
			}()
		}
	}
	return nil
}

// run は tasking の要望 id をタスクに分け、tasked にする。
// 失敗したら要望を open に戻し、編集・削除できるようにする。
func (r *Runner) run(id string) {
	if err := r.breakdown(id); err != nil {
		if errors.Is(err, context.Canceled) {
			return // 終了のための中断。tasking のまま残し、次の起動で続ける
		}
		log.Printf("tasking %s: %v", id, err)
		if err := r.requests.SetStatus(id, docs.StatusTasking, docs.StatusOpen); err != nil {
			log.Printf("tasking %s: revert to open: %v", id, err)
		}
		return
	}
	if err := r.requests.SetStatus(id, docs.StatusTasking, docs.StatusTasked); err != nil {
		log.Printf("tasking %s: finish: %v", id, err)
	}
}

func (r *Runner) breakdown(id string) error {
	// 前回の起動でタスクを作ったあと tasked にする前に止まっていたら、作り直さない。
	existing, err := r.tasks.List()
	if err != nil {
		return fmt.Errorf("list tasks: %w", err)
	}
	for _, t := range existing {
		if t.Request == id {
			return nil
		}
	}

	req, err := r.requests.Get(id)
	if err != nil {
		return fmt.Errorf("get request: %w", err)
	}
	drafts, err := r.b.Breakdown(r.ctx, req)
	if err != nil {
		return fmt.Errorf("breakdown: %w", err)
	}
	for _, d := range drafts {
		if _, err := r.tasks.Add(r.ctx, d.Title, d.Body, docs.Field{Key: "request", Value: id}); err != nil {
			return fmt.Errorf("add task: %w", err)
		}
	}
	return nil
}
