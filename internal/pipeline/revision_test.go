package pipeline

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"go-claude-front/internal/docs"
)

func (e env) save(t *testing.T, taskID, text string) {
	t.Helper()
	if err := e.r.SaveRevision(taskID, text); err != nil {
		t.Fatal(err)
	}
}

func (e env) revisions(t *testing.T, id string) []docs.Revision {
	t.Helper()
	d, err := e.reqs.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	return d.Revisions
}

func TestReviseByTask(t *testing.T) {
	var passed []docs.Revision
	var during error
	var e env
	fail := true
	e, id, tasks := proposed(t, func(in Input) (Plan, error) {
		passed = in.Request.PendingRevisions()
		during = e.r.SaveRevision(in.Tasks[1].ID, "反映中の書き換え")
		if fail {
			return Plan{}, errors.New("boom")
		}
		return Plan{Delete: []string{in.Tasks[0].ID}}, nil
	})
	if err := e.r.ReviseRequest(id); !errors.Is(err, docs.ErrEmptyRevision) {
		t.Fatalf("revise without revisions err = %v", err)
	}
	e.save(t, tasks[0].ID, "指示1")
	e.save(t, tasks[1].ID, "指示2")
	if err := e.r.Approve(id); !errors.Is(err, docs.ErrPendingRevision) {
		t.Fatalf("approve err = %v", err)
	}
	if s := e.status(t, e.reqs, id); s != docs.StatusReview {
		t.Fatalf("status = %q", s)
	}
	want := []docs.Revision{
		{Task: tasks[0].ID, Title: tasks[0].Title, Text: "指示1"},
		{Task: tasks[1].ID, Title: tasks[1].Title, Text: "指示2"},
	}
	revise := func() {
		t.Helper()
		if err := e.r.ReviseRequest(id); err != nil {
			t.Fatal(err)
		}
		e.wait(t, 1)
		if !slices.Equal(passed, want) || !errors.Is(during, docs.ErrStatusChanged) {
			t.Fatalf("passed = %+v, save while revising err = %v", passed, during)
		}
	}

	// 失敗したら、元の指示が残り、直して出し直せる。
	revise()
	if got := e.revisions(t, id); !slices.Equal(got, want) {
		t.Fatalf("revisions after failure = %+v", got)
	}
	e.save(t, tasks[1].ID, "直した指示2")
	want[1].Text = "直した指示2"

	// 成功したら、消えたタスクへの指示も含めて記録に残る。
	fail = false
	revise()
	for i := range want {
		want[i].Applied = true
	}
	if got := e.revisions(t, id); !slices.Equal(got, want) {
		t.Fatalf("revisions after success = %+v", got)
	}
	if err := e.r.SaveRevision(tasks[0].ID, "x"); !errors.Is(err, docs.ErrNotFound) {
		t.Fatalf("save to deleted task err = %v", err)
	}
	e.approve(t, id)
	if err := e.r.SaveRevision(tasks[1].ID, "x"); !errors.Is(err, docs.ErrStatusChanged) {
		t.Fatalf("save after approval err = %v", err)
	}
}

// 反映の途中で終了しても、次の起動で同じ指示を反映する。
func TestResumeRevision(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	e, id, tasks := proposed(t, func(Input) (Plan, error) {
		cancel()
		return Plan{}, ctx.Err()
	})
	e.r.ctx = ctx
	e.save(t, tasks[0].ID, "指示1")
	want := e.revisions(t, id)
	if err := e.r.ReviseRequest(id); err != nil {
		t.Fatal(err)
	}
	e.wait(t, 1)
	if s := e.status(t, e.reqs, id); s != docs.StatusTasking || !slices.Equal(e.revisions(t, id), want) {
		t.Fatalf("status = %q, revisions = %+v", s, e.revisions(t, id))
	}

	e.r.ctx, e.r.p = context.Background(), DummyPlanner{}
	if err := e.r.Resume(); err != nil {
		t.Fatal(err)
	}
	e.wait(t, 1)
	want[0].Applied = true
	if got := e.revisions(t, id); !slices.Equal(got, want) {
		t.Fatalf("revisions = %+v", got)
	}
	// 仮の実装は、指示のあるタスクだけを直す。
	first, _ := e.tasks.Get(tasks[0].ID)
	second, _ := e.tasks.Get(tasks[1].ID)
	if !strings.Contains(first.Body, "（仮の修正）指示1") || second.Body != "" {
		t.Errorf("tasks = %+v, %+v", first, second)
	}
}

// 消したタスクへの指示は、承認を妨げない。
func TestDeletedTaskRevision(t *testing.T) {
	e, id, tasks := proposed(t, nil)
	e.save(t, tasks[0].ID, "指示1")
	e.save(t, tasks[1].ID, "指示2")
	if err := e.tasks.Delete(tasks[0].ID); err != nil {
		t.Fatal(err)
	}
	e.r.DropOrphanRevisions(id)
	if got := e.revisions(t, id); len(got) != 1 || got[0].Task != tasks[1].ID {
		t.Fatalf("revisions = %+v", got)
	}
	// 消している途中で終了し、指示だけが残っていても承認できる。
	e.save(t, tasks[1].ID, "")
	if err := e.reqs.SaveRevision(id, tasks[0].ID, "消えたタスク", "残り"); err != nil {
		t.Fatal(err)
	}
	e.approve(t, id)
}

// 反映のあいだに利用者がタスクを消したときも、1件も残らない案は失敗にする。指示は、消えたタスクへのものだけ消す。
func TestReviseAllDeletedMeanwhile(t *testing.T) {
	var e env
	e, id, tasks := proposed(t, func(in Input) (Plan, error) {
		if err := e.tasks.Delete(in.Tasks[0].ID); err != nil {
			t.Error(err)
		}
		return Plan{Delete: []string{in.Tasks[1].ID}}, nil
	})
	e.save(t, tasks[0].ID, "指示1")
	e.save(t, tasks[1].ID, "指示2")
	if err := e.r.ReviseRequest(id); err != nil {
		t.Fatal(err)
	}
	e.wait(t, 1)
	d, _ := e.reqs.Get(id)
	if d.Status != docs.StatusReview || !strings.Contains(d.Error, "1件も残らない") || len(d.Revisions) != 1 || d.Revisions[0].Task != tasks[1].ID {
		t.Fatalf("request = %+v", d)
	}
	if _, err := e.tasks.Get(tasks[1].ID); err != nil {
		t.Errorf("task should remain: %v", err)
	}
}

// 仮の実装に、タスクへの指示と、前の版で残った要望全体への指示を一緒に渡しても、反映できる案になる。
func TestDummyRevisions(t *testing.T) {
	e, id, tasks := proposed(t, nil)
	e.r.p = DummyPlanner{}
	e.save(t, tasks[1].ID, "指示2")
	if err := e.reqs.SaveRevision(id, "", "", "全体"); err != nil {
		t.Fatal(err)
	}
	if err := e.r.ReviseRequest(id); err != nil {
		t.Fatal(err)
	}
	e.wait(t, 1)
	d, _ := e.reqs.Get(id)
	if d.Error != "" || len(d.Revisions) != 2 || len(d.PendingRevisions()) != 0 {
		t.Fatalf("request = %+v", d)
	}
	if got, _ := e.r.tasksOf(id); len(got) != 3 {
		t.Errorf("tasks = %+v", got)
	}
}
