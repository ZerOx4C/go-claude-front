// Package pipeline は要望をタスクに分ける処理と、タスクの作業を、画面の操作とは別に裏で進める。
//
// 要望のステータスは open → tasking → tasked → done、
// タスクのステータスは open → working → done と移る。
// 要望はタスクがすべて done になったら done にする。
package pipeline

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

// Worker はタスクの作業をする。
// 将来は Claude に作業させる実装に差し替える。
type Worker interface {
	Work(ctx context.Context, task docs.Detail) error
}

// DummyBreakdowner は Delay だけ待ってから、要望と同じ名前と本文のタスクを1件返す仮の Breakdowner。
// Claude との連携ができるまで使う。
type DummyBreakdowner struct {
	Delay time.Duration
}

// Breakdown は Delay だけ待ち、要望と同じ名前と本文の案を1件返す。
func (d DummyBreakdowner) Breakdown(ctx context.Context, request docs.Detail) ([]Draft, error) {
	if err := sleep(ctx, d.Delay); err != nil {
		return nil, err
	}
	return []Draft{{Title: request.Title, Body: request.Body}}, nil
}

// DummyWorker は Delay だけ待ってから作業を終えたことにする仮の Worker。
// Claude との連携ができるまで使う。
type DummyWorker struct {
	Delay time.Duration
}

// Work は Delay だけ待ち、何もせずに成功を返す。
func (d DummyWorker) Work(ctx context.Context, _ docs.Detail) error {
	return sleep(ctx, d.Delay)
}

func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-time.After(d):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Runner は要望のタスク化とタスクの作業を、1件ずつ別の goroutine で進める。
type Runner struct {
	ctx      context.Context
	requests *docs.Store
	tasks    *docs.Store
	b        Breakdowner
	w        Worker
	done     func(id string) // テスト用。要望やタスク1件の処理が終わったら呼ぶ
}

// NewRunner は Runner を返す。ctx が終わると進行中の処理をやめる。
// やめた要望やタスクは tasking・working のまま残り、次の起動の Resume で続ける。
func NewRunner(ctx context.Context, requests, tasks *docs.Store, b Breakdowner, w Worker) *Runner {
	return &Runner{ctx: ctx, requests: requests, tasks: tasks, b: b, w: w, done: func(string) {}}
}

// StartRequest は未着手の要望 id を tasking にしてからタスク化を始める。
// tasking にするところまでは済ませてから戻り、タスク化そのものの終わりは待たない。
// 戻ったあとに要望を読めば、必ず tasking 以降の状態になっている。
func (r *Runner) StartRequest(id string) error {
	if err := r.requests.SetStatus(id, docs.StatusOpen, docs.StatusTasking); err != nil {
		return err
	}
	r.goRun(id, r.runRequest)
	return nil
}

// StartTask は未着手のタスク id を working にしてから作業を始める。StartRequest と同じく、作業の終わりは待たない。
func (r *Runner) StartTask(id string) error {
	if err := r.tasks.SetStatus(id, docs.StatusOpen, docs.StatusWorking); err != nil {
		return err
	}
	r.goRun(id, r.runTask)
	return nil
}

// Resume は前回の終了で途中で止まった要望(tasking)とタスク(working)の処理を続ける。
func (r *Runner) Resume() error {
	reqs, err := r.requests.List()
	if err != nil {
		return err
	}
	for _, it := range reqs {
		if it.Status == docs.StatusTasking {
			r.goRun(it.ID, r.runRequest)
		}
	}
	tasks, err := r.tasks.List()
	if err != nil {
		return err
	}
	for _, it := range tasks {
		if it.Status == docs.StatusWorking {
			r.goRun(it.ID, r.runTask)
		}
	}
	return nil
}

// CheckRequestDone は要望 requestID のタスクがすべて完了していれば、要望を done にする。
// タスクが1件も無ければ何もしない。タスクの完了のほか、タスクを削除したあとにも呼ぶ。
func (r *Runner) CheckRequestDone(requestID string) {
	if requestID == "" {
		return
	}
	tasks, err := r.tasks.List()
	if err != nil {
		log.Printf("check request %s done: %v", requestID, err)
		return
	}
	n := 0
	for _, t := range tasks {
		if t.Request != requestID {
			continue
		}
		if t.Status != docs.StatusDone {
			return
		}
		n++
	}
	if n == 0 {
		return
	}
	// tasked でなければ(まだ tasking、すでに done など)書き換えない。
	err = r.requests.SetStatus(requestID, docs.StatusTasked, docs.StatusDone)
	if err != nil && !errors.Is(err, docs.ErrStatusChanged) {
		log.Printf("check request %s done: %v", requestID, err)
	}
}

func (r *Runner) goRun(id string, run func(string)) {
	go func() {
		defer r.done(id)
		run(id)
	}()
}

// runRequest は tasking の要望 id をタスクに分け、タスクの作業を始めてから要望を tasked にする。
// タスク化に失敗したら要望を open に戻し、編集・削除できるようにする。
func (r *Runner) runRequest(id string) {
	taskIDs, err := r.breakdown(id)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return // 終了のための中断。tasking のまま残し、次の起動で続ける
		}
		log.Printf("tasking %s: %v", id, err)
		if err := r.requests.SetStatus(id, docs.StatusTasking, docs.StatusOpen); err != nil {
			log.Printf("tasking %s: revert to open: %v", id, err)
		}
		return
	}
	// タスクを working にしてから要望を tasked にする。逆の順だと、画面が「要望は tasked、タスクは open」の
	// 間を読んだときに、進行中のものが無いと見て読み直しをやめてしまう。
	for _, tid := range taskIDs {
		if err := r.StartTask(tid); err != nil {
			log.Printf("tasking %s: start task %s: %v", id, tid, err)
		}
	}
	if err := r.requests.SetStatus(id, docs.StatusTasking, docs.StatusTasked); err != nil {
		log.Printf("tasking %s: finish: %v", id, err)
		return
	}
	// tasked にする前にタスクの作業が終わっていた場合に備えて、ここでも完了を確かめる。
	r.CheckRequestDone(id)
}

// breakdown は要望 id をタスクに分けて保存し、作業を始めるタスクの ID を返す。
func (r *Runner) breakdown(id string) ([]string, error) {
	// 前回の起動でタスクを作ったあと tasked にする前に止まっていたら、作り直さずに未着手のものを返す。
	existing, err := r.tasks.List()
	if err != nil {
		return nil, fmt.Errorf("list tasks: %w", err)
	}
	var ids []string
	found := false
	for _, t := range existing {
		if t.Request == id {
			found = true
			if t.Status == docs.StatusOpen {
				ids = append(ids, t.ID)
			}
		}
	}
	if found {
		return ids, nil
	}

	req, err := r.requests.Get(id)
	if err != nil {
		return nil, fmt.Errorf("get request: %w", err)
	}
	drafts, err := r.b.Breakdown(r.ctx, req)
	if err != nil {
		return nil, fmt.Errorf("breakdown: %w", err)
	}
	for _, d := range drafts {
		t, err := r.tasks.Add(r.ctx, d.Title, d.Body, docs.Field{Key: "request", Value: id})
		if err != nil {
			return nil, fmt.Errorf("add task: %w", err)
		}
		ids = append(ids, t.ID)
	}
	return ids, nil
}

// runTask は working のタスク id の作業をして done にし、要望の完了を確かめる。
// 作業に失敗したらタスクを open に戻す。
func (r *Runner) runTask(id string) {
	task, err := r.tasks.Get(id)
	if err == nil {
		err = r.w.Work(r.ctx, task)
	}
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return // 終了のための中断。working のまま残し、次の起動で続ける
		}
		log.Printf("working %s: %v", id, err)
		if err := r.tasks.SetStatus(id, docs.StatusWorking, docs.StatusOpen); err != nil {
			log.Printf("working %s: revert to open: %v", id, err)
		}
		return
	}
	if err := r.tasks.SetStatus(id, docs.StatusWorking, docs.StatusDone); err != nil {
		log.Printf("working %s: finish: %v", id, err)
		return
	}
	r.CheckRequestDone(task.Request)
}
