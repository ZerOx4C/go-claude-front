package pipeline

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"go-claude-front/internal/docs"
)

// proposed は chain で2件のタスクに分けて承認待ちにした要望と、そのタスク(作った順)を返す。
// そのあとの修正指示は revise が受け持つ。
func proposed(t *testing.T, revise planFunc) (env, string, []docs.Item) {
	t.Helper()
	e := setupPaused(t, chain, quickWorker{})
	req, _ := e.reqs.Add("要望", "test-slug", "")
	if err := e.r.StartRequest(req.ID); err != nil {
		t.Fatal(err)
	}
	e.wait(t, 1)
	tasks, err := e.r.tasksOf(req.ID)
	if err != nil || len(tasks) != 2 {
		t.Fatalf("tasks = %+v, %v", tasks, err)
	}
	e.r.p = revise
	return e, req.ID, tasks
}

func TestPlanRecordsFields(t *testing.T) {
	other := ""
	e := setupPaused(t, planFunc(func(in Input) (Plan, error) {
		if len(in.Others) != 1 || in.Others[0].ID != other || len(in.Tasks) != 0 {
			t.Errorf("input = %+v", in)
		}
		return Plan{Session: "s1", Add: []Draft{
			{Key: "t2", Title: "後", Slug: "second", Repo: "repo-b", Difficulty: docs.DifficultyHard, Depends: []string{"t1", other}},
			{Key: "t1", Title: "先", Slug: "first", Repo: "repo-a", Difficulty: docs.DifficultyStandard},
		}}, nil
	}), quickWorker{})
	o, _ := e.tasks.Add("ほかの要望のタスク", "other", "", docs.Field{Key: "request", Value: "other"})
	other = o.ID
	finished, _ := e.tasks.Add("終わったタスク", "finished", "", docs.Field{Key: "request", Value: "other"})
	e.tasks.SetStatus(finished.ID, docs.StatusOpen, docs.StatusDone)
	archived, _ := e.tasks.Add("アーカイブしたタスク", "archived", "", docs.Field{Key: "request", Value: "other"})
	e.tasks.SetStatus(archived.ID, docs.StatusOpen, docs.StatusArchived)

	req, _ := e.reqs.Add("要望", "test-slug", "")
	// 途中まで作って止まっていたタスクは、作り直す。
	e.tasks.Propose("作りかけ", "half", "", docs.Field{Key: "request", Value: req.ID})
	if err := e.r.StartRequest(req.ID); err != nil {
		t.Fatal(err)
	}
	e.wait(t, 1)

	tasks, _ := e.r.tasksOf(req.ID)
	if len(tasks) != 2 {
		t.Fatalf("tasks = %+v", tasks)
	}
	slices.SortFunc(tasks, func(a, b docs.Item) int { return strings.Compare(a.Repos[0], b.Repos[0]) })
	first, second := tasks[0], tasks[1]
	if first.Difficulty != docs.DifficultyStandard || len(first.Depends) != 0 {
		t.Errorf("first = %+v", first)
	}
	if second.Difficulty != docs.DifficultyHard || !slices.Equal(second.Depends, []string{first.ID, other}) {
		t.Errorf("second = %+v", second)
	}
	d, _ := e.reqs.Get(req.ID)
	slices.Sort(d.Repos)
	if d.Status != docs.StatusReview || d.Session != "s1" || !slices.Equal(d.Repos, []string{"repo-a", "repo-b"}) {
		t.Errorf("request = %+v", d)
	}
}

func TestRevise(t *testing.T) {
	e, id, tasks := proposed(t, func(in Input) (Plan, error) {
		if len(in.Request.Questions) == 0 {
			return Plan{Questions: []docs.Question{{Text: "どこまで?"}}}, nil
		}
		return Plan{
			Add:    []Draft{{Key: "n", Title: "追加", Slug: "added", Body: in.Request.PendingRevisions()[0].Text, Repo: "r2"}},
			Change: []Change{{ID: in.Tasks[1].ID, Draft: Draft{Title: "変更", Body: "新しい本文", Repo: "r1", Depends: []string{"n", in.Tasks[0].ID}}}},
			Delete: []string{in.Tasks[0].ID},
		}, nil
	})
	if err := e.r.ReviseRequest(id); !errors.Is(err, docs.ErrEmptyRevision) {
		t.Fatalf("empty revision err = %v", err)
	}
	e.save(t, tasks[0].ID, " 直して ")
	if err := e.r.ReviseRequest(id); err != nil {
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
	if err := e.r.ReviseRequest(id); !errors.Is(err, docs.ErrStatusChanged) {
		t.Fatalf("revise while asking err = %v", err)
	}
	if err := e.r.AnswerRequest(id, map[int]docs.Answer{0: {Text: "全部"}}); err != nil {
		t.Fatal(err)
	}
	e.wait(t, 1)

	d, _ := e.reqs.Get(id)
	if d.Status != docs.StatusReview || !slices.Equal(d.Revisions, []docs.Revision{{Task: tasks[0].ID, Title: tasks[0].Title, Text: "直して", Applied: true}}) || len(d.Questions) != 1 {
		t.Fatalf("request = %+v", d)
	}
	got, _ := e.r.tasksOf(id)
	if len(got) != 2 {
		t.Fatalf("tasks = %+v", got)
	}
	added := ""
	for _, it := range got {
		if it.ID == tasks[0].ID || it.Status != docs.StatusReview {
			t.Fatalf("task = %+v", it)
		}
		if it.ID != tasks[1].ID {
			added = it.ID
		}
	}
	// 消した1件目は依存先からも外れ、足したタスクは ID に置き換わる。
	changed, _ := e.tasks.Get(tasks[1].ID)
	if changed.Title != "変更" || changed.Body != "新しい本文" || !slices.Equal(changed.Repos, []string{"r1"}) || !slices.Equal(changed.Depends, []string{added}) {
		t.Fatalf("changed = %+v", changed)
	}

	e.approve(t, id)
	got, _ = e.r.tasksOf(id)
	if got[0].Status != docs.StatusOpen || got[1].Status != docs.StatusOpen || e.status(t, e.reqs, id) != docs.StatusTasked {
		t.Fatalf("approved tasks = %+v", got)
	}
}

// 消したタスクは、触れていないタスクの依存先からも外れる。
func TestReviseDeletePrunesDepends(t *testing.T) {
	e, id, tasks := proposed(t, func(in Input) (Plan, error) {
		return Plan{Delete: []string{in.Tasks[0].ID}}, nil
	})
	e.save(t, tasks[0].ID, "要らない")
	if err := e.r.ReviseRequest(id); err != nil {
		t.Fatal(err)
	}
	e.wait(t, 1)
	if d, _ := e.tasks.Get(tasks[1].ID); d.Title != "要望2" || len(d.Depends) != 0 {
		t.Fatalf("task = %+v", d)
	}
}

func TestBadPlans(t *testing.T) {
	ok := Draft{Key: "n", Title: "1", Slug: "ok"}
	with := func(f func(d *Draft)) Draft { d := ok; f(&d); return d }
	tests := map[string]struct {
		plan func(tasks []docs.Detail) Plan
		want string
	}{
		"案が空":        {func([]docs.Detail) Plan { return Plan{} }, "空"},
		"slug が無い":   {func([]docs.Detail) Plan { return Plan{Add: []Draft{ok, {Key: "m", Title: "2", Slug: "日本語"}}} }, "保存"},
		"名前が無い":      {func([]docs.Detail) Plan { return Plan{Add: []Draft{with(func(d *Draft) { d.Title = " " })}} }, "名前"},
		"key の重なり":   {func([]docs.Detail) Plan { return Plan{Add: []Draft{ok, ok}} }, "key"},
		"知らないタスクを消す": {func([]docs.Detail) Plan { return Plan{Add: []Draft{ok}, Delete: []string{"other"}} }, "other"},
		"知らない依存先": {func([]docs.Detail) Plan {
			return Plan{Add: []Draft{with(func(d *Draft) { d.Depends = []string{"none"} })}}
		}, "none"},
		"全部消す": {func(ts []docs.Detail) Plan { return Plan{Delete: []string{ts[0].ID, ts[1].ID, ts[0].ID}} }, "1件も残らない"},
		"循環": {func(ts []docs.Detail) Plan {
			return Plan{Change: []Change{{ID: ts[0].ID, Draft: Draft{Title: "x", Depends: []string{ts[1].ID}}}}}
		}, "循環"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			e, id, tasks := proposed(t, func(in Input) (Plan, error) {
				p := tt.plan(in.Tasks)
				p.Session = "s"
				return p, nil
			})
			want := docs.Revision{Task: tasks[0].ID, Title: tasks[0].Title, Text: "指示1"}
			e.save(t, want.Task, want.Text)
			if err := e.r.ReviseRequest(id); err != nil {
				t.Fatal(err)
			}
			e.wait(t, 1)
			// 修正に失敗したら、タスクはそのままで承認待ちに戻る。会話は続けない。
			d, _ := e.reqs.Get(id)
			if d.Status != docs.StatusReview || !strings.Contains(d.Error, tt.want) || !slices.Equal(d.PendingRevisions(), []docs.Revision{want}) || d.Session != "" {
				t.Errorf("request = %+v", d)
			}
			got, _ := e.r.tasksOf(id)
			if len(got) != 2 || got[0].ID != tasks[0].ID || got[0].Title != tasks[0].Title || got[1].ID != tasks[1].ID {
				t.Errorf("tasks = %+v", got)
			}

			// 出し直すと、反映できなかった指示を置き換える。
			e.r.p = DummyPlanner{}
			e.save(t, want.Task, "指示2")
			if err := e.r.ReviseRequest(id); err != nil {
				t.Fatal(err)
			}
			e.wait(t, 1)
			want.Text, want.Applied = "指示2", true
			d, _ = e.reqs.Get(id)
			if d.Status != docs.StatusReview || d.Error != "" || !slices.Equal(d.Revisions, []docs.Revision{want}) {
				t.Errorf("after resend = %+v", d)
			}
		})
	}
}

// 初めてのタスク化で案を保存できなければ、作りかけのタスクを残さずに失敗にする。
func TestFailureDiscardsTasks(t *testing.T) {
	e := setupPaused(t, planFunc(func(Input) (Plan, error) {
		return Plan{Add: []Draft{{Key: "a", Title: "1", Slug: "ok"}, {Key: "b", Title: "2", Slug: "日本語"}}}, nil
	}), quickWorker{})
	req, _ := e.reqs.Add("要望", "test-slug", "")
	if err := e.r.StartRequest(req.ID); err != nil {
		t.Fatal(err)
	}
	e.wait(t, 1)
	if s := e.status(t, e.reqs, req.ID); s != docs.StatusFailed {
		t.Errorf("status = %q", s)
	}
	if list, _ := e.tasks.List(); len(list) != 0 {
		t.Errorf("tasks = %+v", list)
	}
}

func TestApproveNeedsTasks(t *testing.T) {
	e, id, tasks := proposed(t, nil)
	// 承認待ちのタスクは消せる。
	for _, it := range tasks {
		if err := e.tasks.Delete(it.ID); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.r.Approve(id); !errors.Is(err, ErrNoTasks) {
		t.Fatalf("approve err = %v", err)
	}
}

func TestDeleteRequestDeletesTasks(t *testing.T) {
	for _, status := range []string{docs.StatusReview, docs.StatusAsking} {
		t.Run(status, func(t *testing.T) {
			e, id, tasks := proposed(t, nil)
			// 修正指示のあとの質問中も、タスクが残っている。
			if status == docs.StatusAsking {
				if err := e.reqs.SetStatus(id, docs.StatusReview, docs.StatusAsking); err != nil {
					t.Fatal(err)
				}
			}
			other, _ := e.tasks.Add("ほかの要望のタスク", "other", "", docs.Field{Key: "request", Value: "other-request"})
			var discarded []string
			if err := e.r.DeleteRequest(id, func(d docs.Detail) { discarded = append(discarded, d.ID) }); err != nil {
				t.Fatal(err)
			}
			if _, err := e.reqs.Get(id); !errors.Is(err, docs.ErrNotFound) {
				t.Fatalf("request remains: %v", err)
			}
			list, _ := e.tasks.List()
			if len(list) != 1 || list[0].ID != other.ID {
				t.Fatalf("tasks = %+v", list)
			}
			if len(discarded) != len(tasks) {
				t.Fatalf("discarded = %v", discarded)
			}
		})
	}
}

func TestDeleteRequestWhileTasking(t *testing.T) {
	e, id, tasks := proposed(t, nil)
	if err := e.reqs.SetStatus(id, docs.StatusReview, docs.StatusTasking); err != nil {
		t.Fatal(err)
	}
	if err := e.r.DeleteRequest(id, func(docs.Detail) { t.Error("discarded") }); !errors.Is(err, docs.ErrNotOpen) {
		t.Fatalf("err = %v", err)
	}
	if _, err := e.reqs.Get(id); err != nil {
		t.Fatal(err)
	}
	if list, _ := e.tasks.List(); len(list) != len(tasks) {
		t.Fatalf("tasks = %+v", list)
	}
}
