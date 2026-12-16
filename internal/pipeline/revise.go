package pipeline

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"time"

	"go-claude-front/internal/docs"
)

// Change は修正指示に沿った、タスク1件の書き換え。ファイル名は変えないので Draft の Slug は使わない。
type Change struct {
	ID string
	Draft
}

// Revision は修正指示に沿った、タスクの直し方。触れていないタスクはそのまま残す。
type Revision struct {
	Add    []Draft
	Change []Change
	Delete []string
}

// Reviser は承認待ちのタスクを修正指示に沿って直す。指示は request.PendingRevision()、今のタスクは tasks(作った順)。
// 利用者に尋ねたいことがあれば、直し方の代わりに質問を返す。
// 将来は Claude に問い合わせる実装に差し替える。
type Reviser interface {
	Revise(ctx context.Context, request docs.Detail, tasks []docs.Detail) (Revision, []docs.Question, error)
}

// DummyReviser は仮の Reviser。Claude との連携ができるまで使う。
// 追加・書き換え・削除のどれも画面で確かめられるよう、最初のタスクの本文に指示を書き足し、
// ほかにもタスクがあれば最後の1件を消し、無ければ1件足す。
type DummyReviser struct {
	Delay time.Duration
}

// Revise は Delay だけ待って、仮の直し方を返す。
func (d DummyReviser) Revise(ctx context.Context, request docs.Detail, tasks []docs.Detail) (Revision, []docs.Question, error) {
	if err := sleep(ctx, d.Delay); err != nil {
		return Revision{}, nil, err
	}
	add := Draft{Title: "（仮の追加）" + request.Title, Slug: "test-slug", Body: request.PendingRevision()}
	if len(request.Repos) > 0 {
		add.Repo = request.Repos[0]
	}
	if len(tasks) == 0 {
		return Revision{Add: []Draft{add}}, nil, nil
	}
	first := tasks[0]
	c := Change{ID: first.ID, Draft: Draft{Title: first.Title, Body: first.Body + "\n\n（仮の修正）" + request.PendingRevision()}}
	if len(first.Repos) > 0 {
		c.Repo = first.Repos[0]
	}
	rev := Revision{Change: []Change{c}}
	if len(tasks) > 1 {
		rev.Delete = []string{tasks[len(tasks)-1].ID}
	} else {
		rev.Add = []Draft{add}
	}
	return rev, nil, nil
}

// ErrNoTasks はタスクが1件も無い要望を承認しようとしたときのエラー。
var ErrNoTasks = errors.New("no tasks")

// Approve は承認待ちの要望 id を tasked にし、そのタスクを open にする。再生モードなら、始められるタスクを始める。
func (r *Runner) Approve(id string) error {
	tasks, err := r.tasksOf(id)
	if err != nil {
		return err
	}
	if len(tasks) == 0 {
		return ErrNoTasks
	}
	// 要望を先に進める。タスクを open にする途中で止まったら、次の起動の Resume で続ける。
	if err := r.requests.SetStatus(id, docs.StatusReview, docs.StatusTasked); err != nil {
		return err
	}
	if err := r.openTasks(id); err != nil {
		return err
	}
	r.Schedule()
	return nil
}

// openTasks は要望 requestID の承認待ちのタスクを open にする。
func (r *Runner) openTasks(requestID string) error {
	tasks, err := r.tasksOf(requestID)
	if err != nil {
		return err
	}
	for _, t := range tasks {
		if t.Status != docs.StatusReview {
			continue
		}
		// 承認と同時に消されたタスクは飛ばす。
		if err := r.tasks.SetStatus(t.ID, docs.StatusReview, docs.StatusOpen); err != nil && !errors.Is(err, docs.ErrNotFound) {
			return err
		}
	}
	return nil
}

// tasksOf は要望 requestID のタスクを作った順に返す。
func (r *Runner) tasksOf(requestID string) ([]docs.Item, error) {
	list, err := r.tasks.List()
	if err != nil {
		return nil, fmt.Errorf("タスクの一覧を読めませんでした: %w", err)
	}
	var tasks []docs.Item
	for _, t := range slices.Backward(list) {
		if t.Request == requestID {
			tasks = append(tasks, t)
		}
	}
	return tasks, nil
}

// ReviseRequest は承認待ちの要望 id に修正指示 text を記録し、タスクを直し始める。直し終わりは待たない。
func (r *Runner) ReviseRequest(id, text string) error {
	if err := r.requests.RequestRevision(id, text); err != nil {
		return err
	}
	r.goRun(id, r.runRequest)
	return nil
}

// runRevision は tasking の要望 req のタスクを修正指示に沿って直し、要望を review に戻す。
// 失敗したら、理由を記録して review に戻す。タスクは残っているので、指示を出し直すことも、そのまま承認することもできる。
func (r *Runner) runRevision(req docs.Detail) {
	added, questions, err := r.revise(req)
	if err == nil && len(questions) > 0 {
		// 再開は AnswerRequest から。
		err = r.requests.AskQuestions(req.ID, docs.StatusTasking, questions)
		if err == nil {
			return
		}
	}
	if err == nil {
		err = r.updateDepends(added)
	}
	if err != nil {
		if r.ctx.Err() != nil {
			return // 終了のための中断。tasking のまま残し、次の起動で続ける
		}
		log.Printf("revise %s: %v", req.ID, err)
		r.discard(added)
		if err := r.requests.Fail(req.ID, docs.StatusTasking, docs.StatusReview, err.Error()); err != nil {
			log.Printf("revise %s: record failure: %v", req.ID, err)
		}
		return
	}
	if err := r.requests.FinishRevision(req.ID); err != nil {
		log.Printf("revise %s: finish: %v", req.ID, err)
	}
}

// revise は要望 req のタスクを修正指示に沿って足し、書き換え、消す。足したタスクの ID を返す。
// Reviser が質問を返したら、タスクには触れずに質問を返す。
func (r *Runner) revise(req docs.Detail) ([]string, []docs.Question, error) {
	items, err := r.tasksOf(req.ID)
	if err != nil {
		return nil, nil, err
	}
	known := map[string]bool{}
	tasks := make([]docs.Detail, 0, len(items))
	for _, it := range items {
		t, err := r.tasks.Get(it.ID)
		if err != nil {
			return nil, nil, fmt.Errorf("タスクを読めませんでした: %w", err)
		}
		known[t.ID] = true
		tasks = append(tasks, t)
	}
	rev, questions, err := r.v.Revise(r.ctx, req, tasks)
	if err != nil {
		return nil, nil, fmt.Errorf("タスクを修正できませんでした: %w", err)
	}
	if len(questions) > 0 {
		return nil, questions, nil
	}
	// ほかの要望のタスクに触れないよう、書き換える前にすべて確かめる。
	targets := slices.Clone(rev.Delete)
	for _, c := range rev.Change {
		targets = append(targets, c.ID)
	}
	for _, id := range targets {
		if !known[id] {
			return nil, nil, fmt.Errorf("タスクを修正できませんでした: この要望に無いタスクです: %s", id)
		}
	}

	// 失敗しやすい追加を先にする。失敗しても、足したものを消せば元に戻る。
	var added []string
	for _, d := range rev.Add {
		id, err := r.propose(req.ID, d)
		if err != nil {
			return added, nil, err
		}
		added = append(added, id)
	}
	// 修正を待つあいだに利用者が消したタスクは飛ばす。
	for _, c := range rev.Change {
		var repos []string
		if c.Repo != "" {
			repos = []string{c.Repo}
		}
		if err := r.tasks.Rewrite(c.ID, c.Title, c.Body, repos); err != nil && !errors.Is(err, docs.ErrNotFound) {
			return added, nil, fmt.Errorf("タスクを書き換えられませんでした: %w", err)
		}
	}
	for _, id := range rev.Delete {
		if err := r.tasks.Delete(id); err != nil && !errors.Is(err, docs.ErrNotFound) {
			return added, nil, fmt.Errorf("タスクを消せませんでした: %w", err)
		}
	}
	// 消したタスクを、残ったタスクの依存先から外す。
	deleted := func(id string) bool { return slices.Contains(rev.Delete, id) }
	for _, t := range tasks {
		if deleted(t.ID) || !slices.ContainsFunc(t.Depends, deleted) {
			continue
		}
		deps := slices.DeleteFunc(slices.Clone(t.Depends), deleted)
		if err := r.tasks.SetDepends(t.ID, deps); err != nil && !errors.Is(err, docs.ErrNotFound) {
			return added, nil, fmt.Errorf("依存関係を記録できませんでした: %w", err)
		}
	}
	return added, nil, nil
}

// propose は案 d を要望 requestID の承認待ちのタスクとして保存し、その ID を返す。
func (r *Runner) propose(requestID string, d Draft) (string, error) {
	fields := []docs.Field{{Key: "request", Value: requestID}}
	if d.Repo != "" {
		fields = append(fields, docs.ReposField(d.Repo))
	}
	t, err := r.tasks.Propose(d.Title, d.Slug, d.Body, fields...)
	if err != nil {
		return "", fmt.Errorf("タスクを保存できませんでした: %w", err)
	}
	return t.ID, nil
}

// discard は作りかけのタスクを消す。
func (r *Runner) discard(taskIDs []string) {
	for _, id := range taskIDs {
		if err := r.tasks.Delete(id); err != nil {
			log.Printf("discard task %s: %v", id, err)
		}
	}
}
