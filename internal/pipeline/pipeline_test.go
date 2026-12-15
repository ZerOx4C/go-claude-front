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

func (failingBreakdowner) Breakdown(context.Context, docs.Detail) ([]Draft, []docs.Question, error) {
	return nil, nil, errors.New("boom")
}

type failingWorker struct{}

func (failingWorker) Work(context.Context, docs.Detail) ([]docs.Question, error) {
	return nil, errors.New("boom")
}

// twoTasks は要望1件をタスク2件に分ける Breakdowner。
type twoTasks struct{}

func (twoTasks) Breakdown(_ context.Context, req docs.Detail) ([]Draft, []docs.Question, error) {
	return []Draft{{Title: req.Title + "1"}, {Title: req.Title + "2"}}, nil, nil
}

// quickBreakdowner は質問せずに、Delay のあとで要望と同じ名前と本文のタスクを1件返す。
type quickBreakdowner struct{ Delay time.Duration }

func (q quickBreakdowner) Breakdown(ctx context.Context, req docs.Detail) ([]Draft, []docs.Question, error) {
	if err := sleep(ctx, q.Delay); err != nil {
		return nil, nil, err
	}
	return []Draft{{Title: req.Title, Body: req.Body}}, nil, nil
}

// quickWorker は質問せずに、Delay のあとで作業を終える。
type quickWorker struct{ Delay time.Duration }

func (q quickWorker) Work(ctx context.Context, _ docs.Detail) ([]docs.Question, error) {
	return nil, sleep(ctx, q.Delay)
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
	e := setup(t, quickBreakdowner{Delay: 50 * time.Millisecond}, quickWorker{Delay: 50 * time.Millisecond})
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
	e := setup(t, failingBreakdowner{}, quickWorker{})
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
	e := setup(t, quickBreakdowner{}, quickWorker{})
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

// answerAll はすべての質問に、最初の選択肢を選んで答える回答を返す。
func answerAll(qs []docs.Question) map[int]docs.Answer {
	m := map[int]docs.Answer{}
	for i, q := range qs {
		m[i] = docs.Answer{Selected: q.Options[:1]}
	}
	return m
}

func TestDummyAsksThenFinishes(t *testing.T) {
	e := setup(t, DummyBreakdowner{}, DummyWorker{})
	req, _ := e.reqs.Add(context.Background(), "要望E", "")
	if err := e.r.StartRequest(req.ID); err != nil {
		t.Fatal(err)
	}
	e.wait(t, 1)

	// タスク化の途中で質問中になる。
	d, _ := e.reqs.Get(req.ID)
	if d.Status != docs.StatusAsking || len(d.Questions) != 2 {
		t.Fatalf("request = %+v", d)
	}
	if list, _ := e.tasks.List(); len(list) != 0 {
		t.Fatalf("tasks before answer = %+v", list)
	}
	// 一部だけ答えても再開しない。
	if err := e.r.AnswerRequest(req.ID, map[int]docs.Answer{0: {Text: "自由記述だけ"}}); err != nil {
		t.Fatal(err)
	}
	if s := e.status(t, e.reqs, req.ID); s != docs.StatusAsking {
		t.Fatalf("status after partial answer = %q", s)
	}
	if err := e.r.AnswerRequest(req.ID, map[int]docs.Answer{1: {Selected: []string{"速さ", "互換性"}}}); err != nil {
		t.Fatal(err)
	}
	if s := e.status(t, e.reqs, req.ID); s != docs.StatusTasking {
		t.Fatalf("status after all answered = %q", s)
	}
	e.wait(t, 2) // タスク化の再開と、タスクの作業(質問まで)

	if s := e.status(t, e.reqs, req.ID); s != docs.StatusTasked {
		t.Fatalf("request status = %q", s)
	}
	list, _ := e.tasks.List()
	if len(list) != 1 {
		t.Fatalf("tasks = %+v", list)
	}
	task, _ := e.tasks.Get(list[0].ID)
	if task.Status != docs.StatusAsking || len(task.Questions) != 2 {
		t.Fatalf("task = %+v", task)
	}
	if err := e.r.AnswerTask(task.ID, answerAll(task.Questions)); err != nil {
		t.Fatal(err)
	}
	e.wait(t, 1)
	if s := e.status(t, e.tasks, task.ID); s != docs.StatusDone {
		t.Fatalf("task status = %q", s)
	}
	if s := e.status(t, e.reqs, req.ID); s != docs.StatusDone {
		t.Fatalf("request status = %q", s)
	}
}

func TestResumeAnsweredAsking(t *testing.T) {
	e := setup(t, DummyBreakdowner{}, quickWorker{})
	ctx := context.Background()
	// すべて回答済みなのに asking のまま止まった要望と、回答待ちの要望。
	answered, _ := e.reqs.Add(ctx, "回答済み", "")
	waiting, _ := e.reqs.Add(ctx, "回答待ち", "")
	for _, id := range []string{answered.ID, waiting.ID} {
		e.reqs.SetStatus(id, docs.StatusOpen, docs.StatusTasking)
		e.reqs.AskQuestions(id, docs.StatusTasking, dummyQuestions("x"))
	}
	if _, err := e.reqs.Answer(answered.ID, answerAll(dummyQuestions("x"))); err != nil {
		t.Fatal(err)
	}

	if err := e.r.Resume(); err != nil {
		t.Fatal(err)
	}
	e.wait(t, 2) // 回答済みの要望のタスク化と、そのタスクの作業
	if s := e.status(t, e.reqs, answered.ID); s != docs.StatusDone {
		t.Fatalf("answered status = %q", s)
	}
	if s := e.status(t, e.reqs, waiting.ID); s != docs.StatusAsking {
		t.Fatalf("waiting status = %q", s)
	}
}
