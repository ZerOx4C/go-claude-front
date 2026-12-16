package pipeline

import (
	"context"
	"errors"
	"slices"
	"testing"

	"go-claude-front/internal/docs"
)

// fixedReviser は決まった直し方か質問かエラーを返す Reviser。
type fixedReviser func(request docs.Detail, tasks []docs.Detail) (Revision, []docs.Question, error)

func (f fixedReviser) Revise(_ context.Context, request docs.Detail, tasks []docs.Detail) (Revision, []docs.Question, error) {
	return f(request, tasks)
}

// proposed は2件のタスクに分けて承認待ちにした要望と、そのタスク(作った順)を返す。2件目は1件目に依存する。
func proposed(t *testing.T, v Reviser) (env, string, []docs.Item) {
	t.Helper()
	e := setupWith(t, twoTasks{}, quickWorker{}, chain{})
	e.r.v = v
	req, _ := e.reqs.Add("要望", "test-slug", "")
	if err := e.r.StartRequest(req.ID); err != nil {
		t.Fatal(err)
	}
	e.wait(t, 1)
	tasks, err := e.r.tasksOf(req.ID)
	if err != nil || len(tasks) != 2 {
		t.Fatalf("tasks = %+v, %v", tasks, err)
	}
	return e, req.ID, tasks
}

func TestRevise(t *testing.T) {
	e, id, tasks := proposed(t, fixedReviser(func(req docs.Detail, tasks []docs.Detail) (Revision, []docs.Question, error) {
		if len(req.Questions) == 0 {
			return Revision{}, []docs.Question{{Text: "どこまで?"}}, nil
		}
		return Revision{
			Add:    []Draft{{Title: "追加", Slug: "added", Body: req.PendingRevision(), Repo: "r2"}},
			Change: []Change{{ID: tasks[1].ID, Draft: Draft{Title: "変更", Body: "新しい本文", Repo: "r1"}}},
			Delete: []string{tasks[0].ID},
		}, nil, nil
	}))
	if err := e.r.ReviseRequest(id, " \n"); !errors.Is(err, docs.ErrEmptyRevision) {
		t.Fatalf("empty revision err = %v", err)
	}
	if err := e.r.ReviseRequest(id, " 直して "); err != nil {
		t.Fatal(err)
	}
	e.wait(t, 1)
	// 修正の途中でも質問できる。そのあいだは承認も次の指示も受け付けない。答えると修正に戻る。
	if s := e.status(t, e.reqs, id); s != docs.StatusAsking {
		t.Fatalf("status = %q", s)
	}
	if err := e.r.Approve(id); !errors.Is(err, docs.ErrStatusChanged) {
		t.Fatalf("approve while asking err = %v", err)
	}
	if err := e.r.ReviseRequest(id, "別の指示"); !errors.Is(err, docs.ErrStatusChanged) {
		t.Fatalf("revise while asking err = %v", err)
	}
	if err := e.r.AnswerRequest(id, map[int]docs.Answer{0: {Text: "全部"}}); err != nil {
		t.Fatal(err)
	}
	e.wait(t, 1)

	d, _ := e.reqs.Get(id)
	if d.Status != docs.StatusReview || !slices.Equal(d.Revisions, []docs.Revision{{Text: "直して", Applied: true}}) || len(d.Questions) != 1 {
		t.Fatalf("request = %+v", d)
	}
	got, _ := e.r.tasksOf(id)
	if len(got) != 2 {
		t.Fatalf("tasks = %+v", got)
	}
	for _, it := range got {
		if it.ID == tasks[0].ID || it.Status != docs.StatusReview {
			t.Fatalf("task = %+v", it)
		}
	}
	// 消した1件目は、残ったタスクの依存先からも外れる。
	changed, _ := e.tasks.Get(tasks[1].ID)
	if changed.Title != "変更" || changed.Body != "新しい本文" || !slices.Equal(changed.Repos, []string{"r1"}) || len(changed.Depends) != 0 {
		t.Fatalf("changed = %+v", changed)
	}

	e.approve(t, id)
	got, _ = e.r.tasksOf(id)
	if got[0].Status != docs.StatusOpen || got[1].Status != docs.StatusOpen || e.status(t, e.reqs, id) != docs.StatusTasked {
		t.Fatalf("approved tasks = %+v", got)
	}
}

func TestReviseFailureKeepsTasks(t *testing.T) {
	for name, rev := range map[string]Revision{
		"足せない":       {Add: []Draft{{Title: "1", Slug: "ok"}, {Title: "2", Slug: "日本語"}}},
		"知らないタスクを消す": {Add: []Draft{{Title: "1", Slug: "ok"}}, Delete: []string{"other"}},
	} {
		e, id, tasks := proposed(t, fixedReviser(func(docs.Detail, []docs.Detail) (Revision, []docs.Question, error) { return rev, nil, nil }))
		if err := e.r.ReviseRequest(id, "指示1"); err != nil {
			t.Fatal(err)
		}
		e.wait(t, 1)
		d, _ := e.reqs.Get(id)
		if d.Status != docs.StatusReview || d.Error == "" || d.PendingRevision() != "指示1" {
			t.Errorf("%s: request = %+v", name, d)
		}
		if got, _ := e.r.tasksOf(id); len(got) != 2 || got[0].ID != tasks[0].ID || got[1].ID != tasks[1].ID {
			t.Errorf("%s: tasks = %+v", name, got)
		}

		// 出し直すと、反映できなかった指示を置き換える。
		e.r.v = DummyReviser{}
		if err := e.r.ReviseRequest(id, "指示2"); err != nil {
			t.Fatal(err)
		}
		e.wait(t, 1)
		d, _ = e.reqs.Get(id)
		if d.Status != docs.StatusReview || d.Error != "" || !slices.Equal(d.Revisions, []docs.Revision{{Text: "指示2", Applied: true}}) {
			t.Errorf("%s: after resend = %+v", name, d)
		}
	}
}

func TestApproveNeedsTasks(t *testing.T) {
	e, id, tasks := proposed(t, DummyReviser{})
	// 承認待ちのタスクは消せるが、要望は消せない。
	for _, it := range tasks {
		if err := e.tasks.Delete(it.ID); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.reqs.Delete(id); !errors.Is(err, docs.ErrNotOpen) {
		t.Fatalf("delete request err = %v", err)
	}
	if err := e.r.Approve(id); !errors.Is(err, ErrNoTasks) {
		t.Fatalf("approve err = %v", err)
	}
}
