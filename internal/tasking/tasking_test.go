package tasking

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"go-claude-front/internal/docs"
	"go-claude-front/internal/slug"
)

type failing struct{}

func (failing) Breakdown(context.Context, docs.Detail) ([]Draft, error) {
	return nil, errors.New("boom")
}

func setup(t *testing.T, b Breakdowner) (*Runner, *docs.Store, *docs.Store, chan string) {
	t.Helper()
	dir := t.TempDir()
	reqs := docs.NewStore(filepath.Join(dir, "requests"), slug.Dummy{})
	tasks := docs.NewStore(filepath.Join(dir, "tasks"), slug.Dummy{})
	r := NewRunner(context.Background(), reqs, tasks, b)
	done := make(chan string, 1)
	r.done = func(id string) { done <- id }
	return r, reqs, tasks, done
}

func wait(t *testing.T, done chan string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("timeout")
	}
}

func TestStartCreatesTask(t *testing.T) {
	r, reqs, tasks, done := setup(t, Dummy{Delay: 50 * time.Millisecond})
	req, err := reqs.Add(context.Background(), "要望A", "本文A")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Start(req.ID); err != nil {
		t.Fatal(err)
	}

	// Start から戻った時点で tasking になっている。
	if d, _ := reqs.Get(req.ID); d.Status != docs.StatusTasking {
		t.Fatalf("status while tasking = %q", d.Status)
	}
	wait(t, done)

	if d, _ := reqs.Get(req.ID); d.Status != docs.StatusTasked {
		t.Fatalf("status after = %q", d.Status)
	}
	list, err := tasks.List()
	if err != nil || len(list) != 1 {
		t.Fatalf("tasks = %+v, %v", list, err)
	}
	task, _ := tasks.Get(list[0].ID)
	if task.Title != "要望A" || task.Body != "本文A" || task.Status != docs.StatusOpen || task.Request != req.ID {
		t.Fatalf("task = %+v", task)
	}
}

func TestFailureRevertsToOpen(t *testing.T) {
	r, reqs, tasks, done := setup(t, failing{})
	req, _ := reqs.Add(context.Background(), "要望B", "")
	if err := r.Start(req.ID); err != nil {
		t.Fatal(err)
	}
	wait(t, done)
	if d, _ := reqs.Get(req.ID); d.Status != docs.StatusOpen {
		t.Fatalf("status = %q", d.Status)
	}
	if list, _ := tasks.List(); len(list) != 0 {
		t.Fatalf("tasks = %+v", list)
	}
}

func TestResumeDoesNotDuplicate(t *testing.T) {
	r, reqs, tasks, done := setup(t, Dummy{})
	ctx := context.Background()
	// タスクは作ったが tasked にする前に止まった要望。
	req, _ := reqs.Add(ctx, "要望C", "")
	reqs.SetStatus(req.ID, docs.StatusOpen, docs.StatusTasking)
	tasks.Add(ctx, "要望C", "", docs.Field{Key: "request", Value: req.ID})
	// まだタスクの無い要望。
	req2, _ := reqs.Add(ctx, "要望D", "")
	reqs.SetStatus(req2.ID, docs.StatusOpen, docs.StatusTasking)

	if err := r.Resume(); err != nil {
		t.Fatal(err)
	}
	wait(t, done)
	wait(t, done)
	for _, id := range []string{req.ID, req2.ID} {
		if d, _ := reqs.Get(id); d.Status != docs.StatusTasked {
			t.Fatalf("%s status = %q", id, d.Status)
		}
	}
	if list, _ := tasks.List(); len(list) != 2 {
		t.Fatalf("tasks = %+v", list)
	}
}
