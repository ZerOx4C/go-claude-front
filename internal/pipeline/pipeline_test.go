package pipeline

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"go-claude-front/internal/docs"
	"go-claude-front/internal/slug"
)

type failingBreakdowner struct{}

func (failingBreakdowner) Breakdown(context.Context, docs.Detail) ([]Draft, error) {
	return nil, errors.New("boom")
}

type failingWorker struct{}

func (failingWorker) Work(context.Context, docs.Detail) error { return errors.New("boom") }

// twoTasks は要望1件をタスク2件に分ける Breakdowner。
type twoTasks struct{}

func (twoTasks) Breakdown(_ context.Context, req docs.Detail) ([]Draft, error) {
	return []Draft{{Title: req.Title + "1"}, {Title: req.Title + "2"}}, nil
}

type env struct {
	r     *Runner
	reqs  *docs.Store
	tasks *docs.Store
	done  chan string
}

func setup(t *testing.T, b Breakdowner, w Worker) env {
	t.Helper()
	dir := t.TempDir()
	e := env{
		reqs:  docs.NewStore(filepath.Join(dir, "requests"), slug.Dummy{}),
		tasks: docs.NewStore(filepath.Join(dir, "tasks"), slug.Dummy{}),
		done:  make(chan string, 16),
	}
	e.r = NewRunner(context.Background(), e.reqs, e.tasks, b, w)
	e.r.done = func(id string) { e.done <- id }
	return e
}

// wait は n 件の処理(要望のタスク化とタスクの作業を合わせた数)が終わるのを待つ。
func (e env) wait(t *testing.T, n int) {
	t.Helper()
	for range n {
		select {
		case <-e.done:
		case <-time.After(5 * time.Second):
			t.Fatal("timeout")
		}
	}
}

func (e env) status(t *testing.T, s *docs.Store, id string) string {
	t.Helper()
	d, err := s.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	return d.Status
}

func TestRequestFlowsToDone(t *testing.T) {
	e := setup(t, DummyBreakdowner{Delay: 50 * time.Millisecond}, DummyWorker{Delay: 50 * time.Millisecond})
	req, err := e.reqs.Add(context.Background(), "要望A", "本文A")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.r.StartRequest(req.ID); err != nil {
		t.Fatal(err)
	}
	// StartRequest から戻った時点で tasking になっている。
	if s := e.status(t, e.reqs, req.ID); s != docs.StatusTasking {
		t.Fatalf("status while tasking = %q", s)
	}

	e.wait(t, 1) // タスク化
	list, err := e.tasks.List()
	if err != nil || len(list) != 1 {
		t.Fatalf("tasks = %+v, %v", list, err)
	}
	task, _ := e.tasks.Get(list[0].ID)
	if task.Title != "要望A" || task.Body != "本文A" || task.Request != req.ID {
		t.Fatalf("task = %+v", task)
	}
	if task.Status != docs.StatusWorking || e.status(t, e.reqs, req.ID) != docs.StatusTasked {
		t.Fatalf("task = %q, request = %q", task.Status, e.status(t, e.reqs, req.ID))
	}

	e.wait(t, 1) // 作業
	if s := e.status(t, e.tasks, task.ID); s != docs.StatusDone {
		t.Fatalf("task status = %q", s)
	}
	if s := e.status(t, e.reqs, req.ID); s != docs.StatusDone {
		t.Fatalf("request status = %q", s)
	}
}

func TestRequestDoneOnlyWhenAllTasksDone(t *testing.T) {
	e := setup(t, twoTasks{}, failingWorker{})
	req, _ := e.reqs.Add(context.Background(), "要望", "")
	if err := e.r.StartRequest(req.ID); err != nil {
		t.Fatal(err)
	}
	e.wait(t, 3) // タスク化と、失敗する作業2件

	list, _ := e.tasks.List()
	if len(list) != 2 {
		t.Fatalf("tasks = %+v", list)
	}
	for _, it := range list {
		if it.Status != docs.StatusOpen {
			t.Fatalf("failed task status = %q", it.Status)
		}
	}
	if s := e.status(t, e.reqs, req.ID); s != docs.StatusTasked {
		t.Fatalf("request status = %q", s)
	}

	// 1件を完了にしても要望は tasked のまま。残りを消すと done になる。
	e.tasks.SetStatus(list[0].ID, docs.StatusOpen, docs.StatusDone)
	e.r.CheckRequestDone(req.ID)
	if s := e.status(t, e.reqs, req.ID); s != docs.StatusTasked {
		t.Fatalf("request status after 1 done = %q", s)
	}
	if err := e.tasks.Delete(list[1].ID); err != nil {
		t.Fatal(err)
	}
	e.r.CheckRequestDone(req.ID)
	if s := e.status(t, e.reqs, req.ID); s != docs.StatusDone {
		t.Fatalf("request status after delete = %q", s)
	}
}

func TestBreakdownFailureRevertsToOpen(t *testing.T) {
	e := setup(t, failingBreakdowner{}, DummyWorker{})
	req, _ := e.reqs.Add(context.Background(), "要望B", "")
	if err := e.r.StartRequest(req.ID); err != nil {
		t.Fatal(err)
	}
	e.wait(t, 1)
	if s := e.status(t, e.reqs, req.ID); s != docs.StatusOpen {
		t.Fatalf("status = %q", s)
	}
	if list, _ := e.tasks.List(); len(list) != 0 {
		t.Fatalf("tasks = %+v", list)
	}
}

func TestResume(t *testing.T) {
	e := setup(t, DummyBreakdowner{}, DummyWorker{})
	ctx := context.Background()
	// タスクは作ったが tasked にする前に止まった要望。
	reqC, _ := e.reqs.Add(ctx, "要望C", "")
	e.reqs.SetStatus(reqC.ID, docs.StatusOpen, docs.StatusTasking)
	e.tasks.Add(ctx, "要望C", "", docs.Field{Key: "request", Value: reqC.ID})
	// 作業の途中で止まったタスク。
	reqD, _ := e.reqs.Add(ctx, "要望D", "")
	e.reqs.SetStatus(reqD.ID, docs.StatusOpen, docs.StatusTasking)
	e.reqs.SetStatus(reqD.ID, docs.StatusTasking, docs.StatusTasked)
	taskD, _ := e.tasks.Add(ctx, "要望D", "", docs.Field{Key: "request", Value: reqD.ID})
	e.tasks.SetStatus(taskD.ID, docs.StatusOpen, docs.StatusWorking)

	if err := e.r.Resume(); err != nil {
		t.Fatal(err)
	}
	e.wait(t, 3) // 要望C のタスク化、要望C のタスクの作業、要望D のタスクの作業

	for _, id := range []string{reqC.ID, reqD.ID} {
		if s := e.status(t, e.reqs, id); s != docs.StatusDone {
			t.Fatalf("%s status = %q", id, s)
		}
	}
	if list, _ := e.tasks.List(); len(list) != 2 {
		t.Fatalf("tasks = %+v", list)
	}
}
