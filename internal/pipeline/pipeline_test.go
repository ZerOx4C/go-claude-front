package pipeline

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"go-claude-front/internal/docs"
)

// planFunc は関数を Planner にする。
type planFunc func(in Input) (Plan, error)

func (f planFunc) Plan(_ context.Context, in Input) (Plan, error) { return f(in) }

var failingPlanner = planFunc(func(Input) (Plan, error) { return Plan{}, errors.New("boom") })

// twoTasks は要望1件を、依存関係の無いタスク2件に分ける。
var twoTasks = planFunc(func(in Input) (Plan, error) {
	return Plan{Add: []Draft{
		{Key: "a", Title: in.Request.Title + "1", Slug: "test-slug"},
		{Key: "b", Title: in.Request.Title + "2", Slug: "test-slug"},
	}}, nil
})

// chain は要望1件を、2件目が1件目に依存するタスク2件に分ける。
var chain = planFunc(func(in Input) (Plan, error) {
	p, err := twoTasks(in)
	p.Add[1].Depends = []string{"a"}
	return p, err
})

type failingWorker struct{}

func (failingWorker) Work(context.Context, docs.Detail) ([]docs.Question, error) {
	return nil, errors.New("boom")
}

// quickPlanner は質問せずに、Delay のあとで要望と同じ名前と本文のタスクを1件返す。
type quickPlanner struct{ Delay time.Duration }

func (q quickPlanner) Plan(ctx context.Context, in Input) (Plan, error) {
	if err := sleep(ctx, q.Delay); err != nil {
		return Plan{}, err
	}
	return Plan{Add: []Draft{{Key: "a", Title: in.Request.Title, Slug: "test-slug", Body: in.Request.Body}}}, nil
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

// setup は再生モードの Runner を用意する。
func setup(t *testing.T, p Planner, w Worker) env {
	t.Helper()
	e := setupPaused(t, p, w)
	e.r.playing = true
	return e
}

// setupPaused は一時停止モードの Runner を用意する。
func setupPaused(t *testing.T, p Planner, w Worker) env {
	t.Helper()
	dir := t.TempDir()
	e := env{
		reqs:  docs.NewStore(filepath.Join(dir, "requests")),
		tasks: docs.NewStore(filepath.Join(dir, "tasks")),
		done:  make(chan string, 16),
	}
	e.r = NewRunner(context.Background(), e.reqs, e.tasks, p, w)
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

// approve は要望 id を承認する。
func (e env) approve(t *testing.T, id string) {
	t.Helper()
	if err := e.r.Approve(id); err != nil {
		t.Fatal(err)
	}
}

func TestRequestFlowsToDone(t *testing.T) {
	e := setup(t, quickPlanner{Delay: 50 * time.Millisecond}, quickWorker{Delay: 50 * time.Millisecond})
	req, err := e.reqs.Add("要望A", "test-slug", "本文A")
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
	// 再生モードでも、承認するまでは始めない。
	e.r.Schedule()
	if e.status(t, e.tasks, task.ID) != docs.StatusReview || e.status(t, e.reqs, req.ID) != docs.StatusReview {
		t.Fatalf("task = %q, request = %q", e.status(t, e.tasks, task.ID), e.status(t, e.reqs, req.ID))
	}
	e.approve(t, req.ID)
	task, _ = e.tasks.Get(task.ID)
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
	e := setup(t, twoTasks, failingWorker{})
	req, _ := e.reqs.Add("要望", "test-slug", "")
	if err := e.r.StartRequest(req.ID); err != nil {
		t.Fatal(err)
	}
	e.wait(t, 1) // タスク化
	e.approve(t, req.ID)
	e.wait(t, 2) // 失敗する作業2件

	list, _ := e.tasks.List()
	if len(list) != 2 {
		t.Fatalf("tasks = %+v", list)
	}
	for _, it := range list {
		if it.Status != docs.StatusFailed || it.Error != "boom" {
			t.Fatalf("failed task = %+v", it)
		}
	}
	if s := e.status(t, e.reqs, req.ID); s != docs.StatusTasked {
		t.Fatalf("request status = %q", s)
	}

	// 1件を完了にしても要望は tasked のまま。残りを消すと done になる。
	e.tasks.SetStatus(list[0].ID, docs.StatusFailed, docs.StatusDone)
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

func TestBreakdownFailure(t *testing.T) {
	e := setup(t, failingPlanner, quickWorker{})
	req, _ := e.reqs.Add("要望B", "test-slug", "")
	if err := e.r.StartRequest(req.ID); err != nil {
		t.Fatal(err)
	}
	e.wait(t, 1)
	if d, _ := e.reqs.Get(req.ID); d.Status != docs.StatusFailed || d.Error != "タスクに分けられませんでした: boom" {
		t.Fatalf("request = %+v", d)
	}
	if list, _ := e.tasks.List(); len(list) != 0 {
		t.Fatalf("tasks = %+v", list)
	}

	// 失敗した要望はやり直せる。成功したら理由は消える。
	e.r.p = quickPlanner{}
	if err := e.r.StartRequest(req.ID); err != nil {
		t.Fatal(err)
	}
	e.wait(t, 1)
	e.approve(t, req.ID)
	e.wait(t, 1)
	if d, _ := e.reqs.Get(req.ID); d.Status != docs.StatusDone || d.Error != "" {
		t.Fatalf("request after retry = %+v", d)
	}
}

func TestRetryTask(t *testing.T) {
	e := setup(t, quickPlanner{}, failingWorker{})
	task, _ := e.tasks.Add("タスク", "test-slug", "")
	if err := e.r.RetryTask(task.ID); !errors.Is(err, docs.ErrStatusChanged) {
		t.Fatalf("RetryTask on open task err = %v", err)
	}
	e.r.Schedule()
	e.wait(t, 1)
	// 失敗したタスクは、再生モードでも自動では始めない。
	e.r.Schedule()
	if s := e.status(t, e.tasks, task.ID); s != docs.StatusFailed {
		t.Fatalf("status after schedule = %q", s)
	}
	// やり直しは一時停止モードでもできる。
	e.r.SetPlaying(false)
	e.r.w = quickWorker{}
	if err := e.r.RetryTask(task.ID); err != nil {
		t.Fatal(err)
	}
	e.wait(t, 1)
	if d, _ := e.tasks.Get(task.ID); d.Status != docs.StatusDone || d.Error != "" {
		t.Fatalf("task after retry = %+v", d)
	}
}

func TestStartTaskManually(t *testing.T) {
	e := setupPaused(t, quickPlanner{}, quickWorker{})
	first, _ := e.tasks.Add("先", "test-slug", "")
	second, _ := e.tasks.Add("後", "test-slug", "")
	if err := e.tasks.SetDepends(second.ID, []string{first.ID}); err != nil {
		t.Fatal(err)
	}
	if err := e.r.StartTaskManually(second.ID); !errors.Is(err, ErrDependsNotFinished) {
		t.Fatalf("err = %v", err)
	}
	if s := e.status(t, e.tasks, second.ID); s != docs.StatusOpen {
		t.Fatalf("status = %q", s)
	}
	// 一時停止モードでも、依存先の無いタスクは始められる。
	if err := e.r.StartTaskManually(first.ID); err != nil {
		t.Fatal(err)
	}
	e.wait(t, 1)
	if err := e.r.StartTaskManually(second.ID); err != nil {
		t.Fatal(err)
	}
	e.wait(t, 1)
}

func TestResume(t *testing.T) {
	e := setupPaused(t, quickPlanner{}, quickWorker{})
	// タスクは作ったが review にする前に止まった要望。
	reqC, _ := e.reqs.Add("要望C", "test-slug", "")
	e.reqs.SetStatus(reqC.ID, docs.StatusOpen, docs.StatusTasking)
	e.tasks.Propose("要望C", "test-slug", "", docs.Field{Key: "request", Value: reqC.ID})
	// 作業の途中で止まったタスク。
	reqD, _ := e.reqs.Add("要望D", "test-slug", "")
	e.reqs.SetStatus(reqD.ID, docs.StatusOpen, docs.StatusTasking)
	e.reqs.SetStatus(reqD.ID, docs.StatusTasking, docs.StatusTasked)
	taskD, _ := e.tasks.Add("要望D", "test-slug", "", docs.Field{Key: "request", Value: reqD.ID})
	e.tasks.SetStatus(taskD.ID, docs.StatusOpen, docs.StatusWorking)
	// 承認の途中で、タスクを open にする前に止まった要望。
	reqE, _ := e.reqs.Add("要望E", "test-slug", "")
	e.reqs.SetStatus(reqE.ID, docs.StatusOpen, docs.StatusTasked)
	e.tasks.Propose("要望E", "test-slug", "", docs.Field{Key: "request", Value: reqE.ID})

	if err := e.r.Resume(); err != nil {
		t.Fatal(err)
	}
	e.wait(t, 1) // 要望C のタスク化
	// 作業の途中で止まったタスクは、続けずに中断にする。一時停止モードなので始めない。
	if s := e.status(t, e.tasks, taskD.ID); s != docs.StatusInterrupted {
		t.Fatalf("taskD after resume = %q", s)
	}
	e.approve(t, reqC.ID)
	// 再生モードにすると、中断のタスクも未着手のタスクと一緒に始まる。
	e.r.SetPlaying(true)
	e.wait(t, 3) // 要望C・D・E のタスクの作業

	for _, id := range []string{reqC.ID, reqD.ID, reqE.ID} {
		if s := e.status(t, e.reqs, id); s != docs.StatusDone {
			t.Fatalf("%s status = %q", id, s)
		}
	}
	if list, _ := e.tasks.List(); len(list) != 3 {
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
	e := setup(t, DummyPlanner{}, DummyWorker{})
	req, _ := e.reqs.Add("要望E", "test-slug", "")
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
	e.wait(t, 1) // タスク化の再開
	e.approve(t, req.ID)
	e.wait(t, 1) // タスクの作業(質問まで)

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
	e := setup(t, DummyPlanner{}, quickWorker{})
	// すべて回答済みなのに asking のまま止まった要望と、回答待ちの要望。
	answered, _ := e.reqs.Add("回答済み", "test-slug", "")
	waiting, _ := e.reqs.Add("回答待ち", "test-slug", "")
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
	e.wait(t, 1) // 回答済みの要望のタスク化
	e.approve(t, answered.ID)
	e.wait(t, 1) // そのタスクの作業
	if s := e.status(t, e.reqs, answered.ID); s != docs.StatusDone {
		t.Fatalf("answered status = %q", s)
	}
	if s := e.status(t, e.reqs, waiting.ID); s != docs.StatusAsking {
		t.Fatalf("waiting status = %q", s)
	}
}

func TestResumeInterruptsAnsweredAskingTask(t *testing.T) {
	e := setupPaused(t, quickPlanner{}, quickWorker{})
	answered, _ := e.tasks.Add("回答済み", "test-slug", "")
	waiting, _ := e.tasks.Add("回答待ち", "test-slug", "")
	for _, id := range []string{answered.ID, waiting.ID} {
		e.tasks.SetStatus(id, docs.StatusOpen, docs.StatusWorking)
		e.tasks.AskQuestions(id, docs.StatusWorking, dummyQuestions("x"))
	}
	if _, err := e.tasks.Answer(answered.ID, answerAll(dummyQuestions("x"))); err != nil {
		t.Fatal(err)
	}
	if err := e.r.Resume(); err != nil {
		t.Fatal(err)
	}
	if n := e.r.Active(); n != 0 {
		t.Fatalf("active after resume = %d", n)
	}
	if s := e.status(t, e.tasks, answered.ID); s != docs.StatusInterrupted {
		t.Fatalf("answered status = %q", s)
	}
	if s := e.status(t, e.tasks, waiting.ID); s != docs.StatusAsking {
		t.Fatalf("waiting status = %q", s)
	}
}

func TestResumeTask(t *testing.T) {
	e := setupPaused(t, quickPlanner{}, quickWorker{})
	task, _ := e.tasks.Add("タスク", "test-slug", "")
	if err := e.r.ResumeTask(task.ID); !errors.Is(err, docs.ErrStatusChanged) {
		t.Fatalf("ResumeTask on open task err = %v", err)
	}
	e.tasks.SetStatus(task.ID, docs.StatusOpen, docs.StatusWorking)
	if err := e.r.Resume(); err != nil {
		t.Fatal(err)
	}
	// 中断のタスクは、一時停止モードでは自動で始めない。
	e.r.Schedule()
	if s := e.status(t, e.tasks, task.ID); s != docs.StatusInterrupted {
		t.Fatalf("status after schedule = %q", s)
	}
	// 再開は一時停止モードでもできる。
	if err := e.r.ResumeTask(task.ID); err != nil {
		t.Fatal(err)
	}
	e.wait(t, 1)
	if s := e.status(t, e.tasks, task.ID); s != docs.StatusDone {
		t.Fatalf("status after resume = %q", s)
	}
}

func TestInterruptedBlocksDependents(t *testing.T) {
	e := setupPaused(t, chain, quickWorker{Delay: 30 * time.Millisecond})
	req, _ := e.reqs.Add("要望", "test-slug", "")
	e.r.StartRequest(req.ID)
	e.wait(t, 1)
	e.approve(t, req.ID)
	list, _ := e.tasks.List()
	first, second := list[1], list[0]
	// 1件目の作業中に止まり、次の起動で中断になった。
	e.tasks.SetStatus(first.ID, docs.StatusOpen, docs.StatusWorking)
	if err := e.r.Resume(); err != nil {
		t.Fatal(err)
	}
	e.r.CheckRequestDone(req.ID)
	if s := e.status(t, e.reqs, req.ID); s != docs.StatusTasked {
		t.Fatalf("request with interrupted task = %q", s)
	}

	// 再生すると1件目が続きから進み、2件目は1件目が終わるまで始まらない。
	e.r.SetPlaying(true)
	if s := e.status(t, e.tasks, first.ID); s != docs.StatusWorking {
		t.Fatalf("first after play = %q", s)
	}
	if s := e.status(t, e.tasks, second.ID); s != docs.StatusOpen {
		t.Fatalf("second after play = %q", s)
	}
	e.wait(t, 2)
	if s := e.status(t, e.reqs, req.ID); s != docs.StatusDone {
		t.Fatalf("request = %q", s)
	}
}

func TestPausedThenPlayFollowsDepends(t *testing.T) {
	e := setupPaused(t, chain, quickWorker{Delay: 30 * time.Millisecond})
	if e.r.Playing() {
		t.Fatal("Runner should start paused")
	}
	req, _ := e.reqs.Add("要望", "test-slug", "")
	if err := e.r.StartRequest(req.ID); err != nil {
		t.Fatal(err)
	}
	e.wait(t, 1) // タスク化
	e.approve(t, req.ID)

	// 一時停止モードなので、タスクは未着手のまま。2件目は1件目に依存する。
	list, _ := e.tasks.List()
	if len(list) != 2 {
		t.Fatalf("tasks = %+v", list)
	}
	first, second := list[1], list[0] // 新しい順
	if first.Status != docs.StatusOpen || second.Status != docs.StatusOpen {
		t.Fatalf("paused tasks = %+v", list)
	}
	if len(first.Depends) != 0 || !slices.Equal(second.Depends, []string{first.ID}) {
		t.Fatalf("depends = %v, %v", first.Depends, second.Depends)
	}

	// 再生すると、依存先の無い1件目だけが始まる。
	e.r.SetPlaying(true)
	if s := e.status(t, e.tasks, first.ID); s != docs.StatusWorking {
		t.Fatalf("first after play = %q", s)
	}
	if s := e.status(t, e.tasks, second.ID); s != docs.StatusOpen {
		t.Fatalf("second after play = %q", s)
	}
	// 1件目が終わると2件目が始まり、2件目が終わると要望が完了する。
	e.wait(t, 2)
	for _, id := range []string{first.ID, second.ID} {
		if s := e.status(t, e.tasks, id); s != docs.StatusDone {
			t.Fatalf("%s = %q", id, s)
		}
	}
	if s := e.status(t, e.reqs, req.ID); s != docs.StatusDone {
		t.Fatalf("request = %q", s)
	}
}

func TestPauseStopsStartingNewTasks(t *testing.T) {
	e := setupPaused(t, chain, quickWorker{Delay: 50 * time.Millisecond})
	req, _ := e.reqs.Add("要望", "test-slug", "")
	e.r.StartRequest(req.ID)
	e.wait(t, 1)
	e.approve(t, req.ID)
	list, _ := e.tasks.List()
	first, second := list[1], list[0]

	// 1件目の作業中に一時停止すると、1件目は終わるが2件目は始まらない。
	e.r.SetPlaying(true)
	e.r.SetPlaying(false)
	e.wait(t, 1)
	if s := e.status(t, e.tasks, first.ID); s != docs.StatusDone {
		t.Fatalf("first = %q", s)
	}
	if s := e.status(t, e.tasks, second.ID); s != docs.StatusOpen {
		t.Fatalf("second while paused = %q", s)
	}
}

func TestMissingDependencyCountsAsDone(t *testing.T) {
	e := setup(t, quickPlanner{}, quickWorker{})
	task, _ := e.tasks.Add("タスク", "test-slug", "")
	e.tasks.SetDepends(task.ID, []string{"deleted-task"})
	e.r.Schedule()
	e.wait(t, 1)
	if s := e.status(t, e.tasks, task.ID); s != docs.StatusDone {
		t.Fatalf("status = %q", s)
	}
}

// 終了するときは、処理中のものを数えて確認に使い、中断したあと止まるまで待つ。
func TestActiveAndWait(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	requests, tasks := docs.NewStore(t.TempDir()), docs.NewStore(t.TempDir())
	r := NewRunner(ctx, requests, tasks, quickPlanner{Delay: time.Hour}, quickWorker{})
	if n := r.Active(); n != 0 {
		t.Fatalf("Active before start = %d", n)
	}
	d, err := requests.Add("要望", "test-slug", "本文")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.StartRequest(d.ID); err != nil {
		t.Fatal(err)
	}
	if n := r.Active(); n != 1 {
		t.Fatalf("Active while tasking = %d", n)
	}
	cancel()
	wait, stop := context.WithTimeout(context.Background(), 10*time.Second)
	defer stop()
	r.Wait(wait)
	if n := r.Active(); n != 0 {
		t.Fatalf("Active after Wait = %d", n)
	}
	// 次に起動したときに続けられるよう、tasking のまま残す。
	if got, err := requests.Get(d.ID); err != nil || got.Status != docs.StatusTasking {
		t.Fatalf("status = %v, %v", got.Status, err)
	}
}
