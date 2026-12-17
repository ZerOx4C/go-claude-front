package pipeline

import (
	"errors"
	"testing"

	"go-claude-front/internal/docs"
)

// addAs は文書を追加して、状態を status にする。
func addAs(t *testing.T, s *docs.Store, status string, extra ...docs.Field) string {
	t.Helper()
	it, err := s.Add("文書", "test-slug", "", extra...)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetStatus(it.ID, docs.StatusOpen, status); err != nil {
		t.Fatal(err)
	}
	return it.ID
}

func TestArchiveNotDone(t *testing.T) {
	e := setupPaused(t, quickPlanner{}, quickWorker{})
	for _, status := range []string{docs.StatusOpen, docs.StatusReview, docs.StatusFailed, docs.StatusArchived} {
		req := addAs(t, e.reqs, status)
		sibling := addAs(t, e.tasks, docs.StatusDone, docs.Field{Key: "request", Value: req})
		task := addAs(t, e.tasks, status, docs.Field{Key: "request", Value: req})
		if err := e.r.ArchiveRequest(req, Related{Tasks: []string{sibling}}); !errors.Is(err, docs.ErrStatusChanged) {
			t.Errorf("request %s: %v", status, err)
		}
		if err := e.r.ArchiveTask(task, Related{Request: true, Tasks: []string{sibling}}); !errors.Is(err, docs.ErrStatusChanged) {
			t.Errorf("task %s: %v", status, err)
		}
		if e.status(t, e.reqs, req) != status || e.status(t, e.tasks, task) != status || e.status(t, e.tasks, sibling) != docs.StatusDone {
			t.Errorf("%s: 文書が変わった", status)
		}
	}
}

func TestArchiveRelated(t *testing.T) {
	e := setupPaused(t, quickPlanner{}, quickWorker{})
	req := addAs(t, e.reqs, docs.StatusDone)
	of := docs.Field{Key: "request", Value: req}
	first := addAs(t, e.tasks, docs.StatusDone, of)
	second := addAs(t, e.tasks, docs.StatusDone, of)
	third := addAs(t, e.tasks, docs.StatusDone, of)
	unfinished := addAs(t, e.tasks, docs.StatusFailed, of)
	other := addAs(t, e.tasks, docs.StatusDone, docs.Field{Key: "request", Value: "other"})

	// 指定しなければ、その文書だけをアーカイブする。
	if err := e.r.ArchiveTask(first, Related{}); err != nil {
		t.Fatal(err)
	}
	if e.status(t, e.tasks, first) != docs.StatusArchived || e.status(t, e.tasks, second) != docs.StatusDone || e.status(t, e.reqs, req) != docs.StatusDone {
		t.Fatal("指定していない文書が変わった")
	}
	// 未完了のものと、ほかの要望のものは、指定しても変えない。
	if err := e.r.ArchiveTask(second, Related{Request: true, Tasks: []string{first, third, unfinished, other, "missing"}}); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{first: docs.StatusArchived, second: docs.StatusArchived, third: docs.StatusArchived, unfinished: docs.StatusFailed, other: docs.StatusDone}
	for id, status := range want {
		if got := e.status(t, e.tasks, id); got != status {
			t.Errorf("task %s = %s, want %s", id, got, status)
		}
	}
	if got := e.status(t, e.reqs, req); got != docs.StatusArchived {
		t.Errorf("request = %s", got)
	}

	req = addAs(t, e.reqs, docs.StatusDone)
	task := addAs(t, e.tasks, docs.StatusDone, docs.Field{Key: "request", Value: req})
	if err := e.r.ArchiveRequest(req, Related{Tasks: []string{task, other}}); err != nil {
		t.Fatal(err)
	}
	if e.status(t, e.reqs, req) != docs.StatusArchived || e.status(t, e.tasks, task) != docs.StatusArchived || e.status(t, e.tasks, other) != docs.StatusDone {
		t.Error("要望と指定したタスクだけがアーカイブされていない")
	}
}

func TestArchivedDependencyStarts(t *testing.T) {
	e := setupPaused(t, quickPlanner{}, quickWorker{})
	dep := addAs(t, e.tasks, docs.StatusArchived)
	it, err := e.tasks.Add("後", "after", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.tasks.SetDepends(it.ID, []string{dep}); err != nil {
		t.Fatal(err)
	}
	e.r.SetPlaying(true)
	e.wait(t, 1)
	if got := e.status(t, e.tasks, it.ID); got != docs.StatusDone {
		t.Errorf("status = %s", got)
	}
}

func TestRequestDoneWithArchivedTask(t *testing.T) {
	e := setupPaused(t, quickPlanner{}, quickWorker{})
	req := addAs(t, e.reqs, docs.StatusTasked)
	of := docs.Field{Key: "request", Value: req}
	addAs(t, e.tasks, docs.StatusArchived, of)
	addAs(t, e.tasks, docs.StatusDone, of)
	e.r.CheckRequestDone(req)
	if got := e.status(t, e.reqs, req); got != docs.StatusDone {
		t.Errorf("status = %s", got)
	}
}
