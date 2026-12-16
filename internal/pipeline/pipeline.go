// Package pipeline は要望をタスクに分ける処理と、タスクの作業を、画面の操作とは別に裏で進める。
//
// 要望のステータスは open → tasking → review → tasked → done、
// タスクのステータスは review → open → working → done と移る。
// 要望はタスクがすべて done になったら done にする。
//
// タスクに分け終えた要望と、そのタスクは review(承認待ち)になる。利用者が承認すると tasked と open に進む。
// 修正指示が出されたら要望を tasking に戻し、タスクを足す・書き換える・消すをしてから、もう一度 review にする。
//
// タスクは承認されても自動では始めない。再生モードのあいだだけ、依存先がすべて完了したタスクを始める。
// 一時停止モードでは新しく始めない(作業中のものは続ける)。起動したときは一時停止モード。
//
// タスク化や作業の途中で利用者の判断が要るときは、質問を文書に記録して asking にする。
// すべての質問に回答されたら tasking・working に戻し、回答の入った文書で処理をやり直す。
//
// タスク化や作業に失敗したら、理由を記録して failed にする。利用者がやり直すまで、再生モードでも始めない。
package pipeline

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math/rand/v2"
	"slices"
	"sync"
	"time"

	"go-claude-front/internal/docs"
)

// Draft は作るタスク1件の名前、slug、本文、対象リポジトリ。
type Draft struct {
	Title string
	// Slug はファイル名に使う、内容を表す英語の短い名前。
	Slug string
	Body string
	// Repo は対象リポジトリの名前。タスクの対象は1つだけにする。対象が無ければ空。
	Repo string
}

// RepoSelector は要望の対象リポジトリを決める。タスク化を始めるときに呼ぶ。対象は複数でもよく、無ければ空を返す。
// 将来は、要望の本文と置かれているリポジトリの状況から Claude に判断させる実装に差し替える。
type RepoSelector interface {
	SelectRepos(ctx context.Context, request docs.Detail) ([]string, error)
}

// DummyRepoSelector は常に "dummy-repo" を返す仮の RepoSelector。Claude との連携ができるまで使う。
type DummyRepoSelector struct{}

// SelectRepos は "dummy-repo" だけを返す。
func (DummyRepoSelector) SelectRepos(context.Context, docs.Detail) ([]string, error) {
	return []string{"dummy-repo"}, nil
}

// Breakdowner は要望をタスクの案に分ける。
// 利用者に尋ねたいことがあれば、案の代わりに質問を返す。request.Questions にはそれまでの質問と回答が入っている。
// request.Repos には要望の対象リポジトリが入っている。案ごとに、その中から対象を1つ選ぶ。
// 将来は Claude に問い合わせる実装に差し替える。
type Breakdowner interface {
	Breakdown(ctx context.Context, request docs.Detail) ([]Draft, []docs.Question, error)
}

// Worker はタスクの作業をする。
// 利用者に尋ねたいことがあれば、作業を終える代わりに質問を返す。task.Questions にはそれまでの質問と回答が入っている。
// 将来は Claude に作業させる実装に差し替える。
type Worker interface {
	Work(ctx context.Context, task docs.Detail) ([]docs.Question, error)
}

// Planner はタスクどうしの依存関係を決める。タスクが増えるたびに呼ぶ。
// tasks はすべてのタスク(added を含む)、added は今回増えたタスクの ID。
// 戻り値は依存先を書き換えるタスクの ID と、その新しい依存先。added 以外のタスクを含めてもよい。
// 作業を始めたタスクの依存先は書き換えない。
// 将来は Claude に問い合わせる実装に差し替える。
type Planner interface {
	Plan(ctx context.Context, tasks []docs.Item, added []string) (map[string][]string, error)
}

// DummyPlanner は仮の Planner。Claude との連携ができるまで使う。
// 増えたタスクそれぞれを、それより前に作られたタスクのどれか1件に依存させる。前のタスクが無ければ依存させない。
// 前のタスクだけを選ぶので、依存関係が循環しない。
type DummyPlanner struct {
	// Pick は 0 以上 n 未満の数を返す。nil なら乱数を使う。テストで選び方を決めるのに使う。
	Pick func(n int) int
}

// Plan は added のタスクそれぞれに、それより前に作られたタスクを1件選んで依存先にする。
func (p DummyPlanner) Plan(_ context.Context, tasks []docs.Item, added []string) (map[string][]string, error) {
	pick := p.Pick
	if pick == nil {
		pick = rand.IntN
	}
	// ID は作成日時で始まるので、ID の順が作られた順になる。
	ids := make([]string, len(tasks))
	for i, t := range tasks {
		ids[i] = t.ID
	}
	slices.Sort(ids)
	plan := map[string][]string{}
	for _, id := range added {
		i, ok := slices.BinarySearch(ids, id)
		if !ok || i == 0 {
			continue
		}
		plan[id] = []string{ids[pick(i)]}
	}
	return plan, nil
}

// DummyBreakdowner は仮の Breakdowner。Claude との連携ができるまで使う。
// Delay だけ待ってから、まだ質問していなければ仮の質問を返し、質問済みなら要望と同じ名前と本文のタスクを1件返す。
// タスクの対象リポジトリは、要望の対象リポジトリの最初のものにする。
type DummyBreakdowner struct {
	Delay time.Duration
}

// Breakdown は Delay だけ待ち、初回は仮の質問を、2回目からは要望と同じ名前と本文の案を1件返す。
func (d DummyBreakdowner) Breakdown(ctx context.Context, request docs.Detail) ([]Draft, []docs.Question, error) {
	if err := sleep(ctx, d.Delay); err != nil {
		return nil, nil, err
	}
	if len(request.Questions) == 0 {
		return nil, dummyQuestions("タスクの分け方"), nil
	}
	draft := Draft{Title: request.Title, Slug: "test-slug", Body: request.Body}
	if len(request.Repos) > 0 {
		draft.Repo = request.Repos[0]
	}
	return []Draft{draft}, nil, nil
}

// DummyWorker は仮の Worker。Claude との連携ができるまで使う。
// Delay だけ待ってから、まだ質問していなければ仮の質問を返し、質問済みなら作業を終えたことにする。
type DummyWorker struct {
	Delay time.Duration
}

// Work は Delay だけ待ち、初回は仮の質問を返し、2回目からは何もせずに成功を返す。
func (d DummyWorker) Work(ctx context.Context, task docs.Detail) ([]docs.Question, error) {
	if err := sleep(ctx, d.Delay); err != nil {
		return nil, err
	}
	if len(task.Questions) == 0 {
		return dummyQuestions("作業の進め方"), nil
	}
	return nil, nil
}

// dummyQuestions は画面の確かめに使う仮の質問を返す。ラジオボタンとチェックボックスを1件ずつ。
func dummyQuestions(topic string) []docs.Question {
	return []docs.Question{
		{Text: "（仮の質問）" + topic + "はどちらにしますか？", Options: []string{"案A", "案B"}},
		{Text: "（仮の質問）気をつけることを選んでください。", Multiple: true, Options: []string{"速さ", "読みやすさ", "互換性"}},
	}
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
	s        RepoSelector
	b        Breakdowner
	v        Reviser
	w        Worker
	p        Planner
	done     func(id string) // テスト用。要望やタスク1件の処理が終わったら呼ぶ

	// mu は playing を守り、Schedule を1つずつ動かす。同じタスクを二重に始めないようにする。
	mu      sync.Mutex
	playing bool
}

// NewRunner は Runner を一時停止モードで返す。ctx が終わると進行中の処理をやめる。
// やめた要望やタスクは tasking・working のまま残り、次の起動の Resume で続ける。
func NewRunner(ctx context.Context, requests, tasks *docs.Store, s RepoSelector, b Breakdowner, v Reviser, w Worker, p Planner) *Runner {
	return &Runner{ctx: ctx, requests: requests, tasks: tasks, s: s, b: b, v: v, w: w, p: p, done: func(string) {}}
}

// Playing は再生モードなら true を返す。
func (r *Runner) Playing() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.playing
}

// SetPlaying は再生モード(true)か一時停止モード(false)にする。再生モードにしたら、始められるタスクを始める。
// 一時停止モードにしても、作業中のタスクは止めない。
func (r *Runner) SetPlaying(playing bool) {
	r.mu.Lock()
	r.playing = playing
	r.mu.Unlock()
	r.Schedule()
}

// Schedule は再生モードなら、未着手のタスクのうち依存先がすべて完了したものを始める。
// 依存先が見つからない(削除された)ときは、完了したものとみなす。
// 始めたタスクは working にしてから戻る。タスクが増えたとき、完了したとき、削除したときに呼ぶ。
func (r *Runner) Schedule() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.playing {
		return
	}
	list, err := r.tasks.List()
	if err != nil {
		log.Printf("schedule: %v", err)
		return
	}
	status := map[string]string{}
	for _, t := range list {
		status[t.ID] = t.Status
	}
	// 古いものから始める。
	for _, t := range slices.Backward(list) {
		if t.Status != docs.StatusOpen {
			continue
		}
		ready := true
		for _, dep := range t.Depends {
			if s, ok := status[dep]; ok && s != docs.StatusDone {
				ready = false
				break
			}
		}
		if !ready {
			continue
		}
		if err := r.StartTask(t.ID); err != nil && !errors.Is(err, docs.ErrStatusChanged) {
			log.Printf("schedule: start task %s: %v", t.ID, err)
		}
	}
}

// updateDepends は added のタスクが増えたことを Planner に伝え、返ってきた依存先を記録する。
// 作業を始めたタスクの依存先は書き換えない。
func (r *Runner) updateDepends(added []string) error {
	if len(added) == 0 {
		return nil
	}
	list, err := r.tasks.List()
	if err != nil {
		return fmt.Errorf("依存関係を決められませんでした: %w", err)
	}
	plan, err := r.p.Plan(r.ctx, list, added)
	if err != nil {
		return fmt.Errorf("依存関係を決められませんでした: %w", err)
	}
	for id, deps := range plan {
		if err := r.tasks.SetDepends(id, deps); err != nil && !errors.Is(err, docs.ErrNotOpen) {
			return fmt.Errorf("依存関係を記録できませんでした: %w", err)
		}
	}
	return nil
}

// StartRequest は未着手か失敗した要望 id を tasking にしてからタスク化を始める。
// tasking にするところまでは済ませてから戻り、タスク化そのものの終わりは待たない。
// 戻ったあとに要望を読めば、必ず tasking 以降の状態になっている。
func (r *Runner) StartRequest(id string) error {
	err := r.requests.SetStatus(id, docs.StatusOpen, docs.StatusTasking)
	if errors.Is(err, docs.ErrStatusChanged) {
		err = r.requests.SetStatus(id, docs.StatusFailed, docs.StatusTasking)
	}
	if err != nil {
		return err
	}
	// 前のタスク化が失敗したあとに本文が編集されていることがあるので、対象リポジトリを決め直させる。
	if err := r.requests.SetRepos(id, nil); err != nil {
		log.Printf("clear repos %s: %v", id, err)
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

// RetryTask は失敗したタスク id の作業をやり直す。
// 利用者が1件を選んで始めるので、一時停止モードでも始める。依存先は、失敗する前に始めたときに完了している。
func (r *Runner) RetryTask(id string) error {
	if err := r.tasks.SetStatus(id, docs.StatusFailed, docs.StatusWorking); err != nil {
		return err
	}
	r.goRun(id, r.runTask)
	return nil
}

// AnswerRequest は質問中の要望 id に回答を記録する。すべての質問に回答されたら、タスク化を再開する。
func (r *Runner) AnswerRequest(id string, answers map[int]docs.Answer) error {
	return r.answer(r.requests, id, answers, docs.StatusTasking, r.runRequest)
}

// AnswerTask は質問中のタスク id に回答を記録する。すべての質問に回答されたら、作業を再開する。
func (r *Runner) AnswerTask(id string, answers map[int]docs.Answer) error {
	return r.answer(r.tasks, id, answers, docs.StatusWorking, r.runTask)
}

// answer は回答を記録し、すべて回答済みなら asking から resumed に戻して run で処理をやり直す。
// resumed にするところまでは済ませてから戻る。
func (r *Runner) answer(s *docs.Store, id string, answers map[int]docs.Answer, resumed string, run func(string)) error {
	all, err := s.Answer(id, answers)
	if err != nil || !all {
		return err
	}
	if err := s.SetStatus(id, docs.StatusAsking, resumed); err != nil {
		return err
	}
	r.goRun(id, run)
	return nil
}

// Resume は前回の終了で途中で止まった要望(tasking)とタスク(working)の処理を続ける。
// 質問中(asking)のまま、すべて回答済みになっているもの(回答の記録と再開のあいだで止まったもの)も再開する。
// 未着手のタスクは、再生モードにするまで始めない。
func (r *Runner) Resume() error {
	if err := r.resume(r.requests, docs.StatusTasking, r.runRequest); err != nil {
		return err
	}
	if err := r.resume(r.tasks, docs.StatusWorking, r.runTask); err != nil {
		return err
	}
	// 承認の途中で止まっていたら、残りのタスクも open にする。
	list, err := r.requests.List()
	if err != nil {
		return err
	}
	for _, it := range list {
		if it.Status == docs.StatusTasked {
			if err := r.openTasks(it.ID); err != nil {
				return err
			}
		}
	}
	r.Schedule()
	return nil
}

func (r *Runner) resume(s *docs.Store, running string, run func(string)) error {
	list, err := s.List()
	if err != nil {
		return err
	}
	for _, it := range list {
		switch it.Status {
		case running:
			r.goRun(it.ID, run)
		case docs.StatusAsking:
			d, err := s.Get(it.ID)
			if err != nil {
				return err
			}
			if docs.AllAnswered(d.Questions) {
				if err := s.SetStatus(it.ID, docs.StatusAsking, running); err != nil {
					return err
				}
				r.goRun(it.ID, run)
			}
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

// runRequest は tasking の要望 id の対象リポジトリを決め、要望をタスクに分け、依存関係を決めてから要望を review にする。
// 反映していない修正指示があれば、分ける代わりに今のタスクを直す。
// 途中で失敗したら、作りかけのタスクを消して要望を failed にする。やり直すときは最初から分け直す。
func (r *Runner) runRequest(id string) {
	if req, err := r.requests.Get(id); err == nil && req.PendingRevision() != "" {
		r.runRevision(req)
		return
	}
	taskIDs, questions, err := r.breakdown(id)
	if err == nil && len(questions) > 0 {
		// 質問があれば記録して asking にし、回答を待つ。再開は AnswerRequest から。
		err = r.requests.AskQuestions(id, docs.StatusTasking, questions)
		if err == nil {
			return
		}
	}
	if err == nil {
		err = r.updateDepends(taskIDs)
	}
	if err != nil {
		if r.ctx.Err() != nil {
			return // 終了のための中断。tasking のまま残し、次の起動で続ける
		}
		log.Printf("tasking %s: %v", id, err)
		r.discard(taskIDs)
		if err := r.requests.Fail(id, docs.StatusTasking, docs.StatusFailed, err.Error()); err != nil {
			log.Printf("tasking %s: mark as failed: %v", id, err)
		}
		return
	}
	if err := r.requests.SetStatus(id, docs.StatusTasking, docs.StatusReview); err != nil {
		log.Printf("tasking %s: finish: %v", id, err)
	}
}

// breakdown は要望 id の対象リポジトリを記録し、要望をタスクに分けて保存し、作ったタスクの ID を返す。
// Breakdowner が質問を返したら、タスクは作らずに質問を返す。
// タスクの保存に失敗したら、それまでに作ったタスクの ID をエラーと一緒に返す。
func (r *Runner) breakdown(id string) ([]string, []docs.Question, error) {
	// 前回の起動でタスクを作ったあと review にする前に止まっていたら、作り直さない。
	// 依存関係を決める前に止まっていた場合に備えて、依存先の無い承認待ちのタスクを増えたものとして返す。
	existing, err := r.tasksOf(id)
	if err != nil {
		return nil, nil, err
	}
	var ids []string
	for _, t := range existing {
		if t.Status == docs.StatusReview && len(t.Depends) == 0 {
			ids = append(ids, t.ID)
		}
	}
	if len(existing) > 0 {
		return ids, nil, nil
	}

	req, err := r.requests.Get(id)
	if err != nil {
		return nil, nil, fmt.Errorf("要望を読めませんでした: %w", err)
	}
	// 質問への回答のあとや、途中で止まったあとの再開では、記録済みの対象リポジトリをそのまま使う。
	if len(req.Repos) == 0 {
		repos, err := r.s.SelectRepos(r.ctx, req)
		if err != nil {
			return nil, nil, fmt.Errorf("対象リポジトリを決められませんでした: %w", err)
		}
		if err := r.requests.SetRepos(id, repos); err != nil {
			return nil, nil, fmt.Errorf("対象リポジトリを記録できませんでした: %w", err)
		}
		req.Repos = repos
	}
	drafts, questions, err := r.b.Breakdown(r.ctx, req)
	if err != nil {
		return nil, nil, fmt.Errorf("タスクに分けられませんでした: %w", err)
	}
	if len(questions) > 0 {
		return nil, questions, nil
	}
	for _, d := range drafts {
		taskID, err := r.propose(id, d)
		if err != nil {
			return ids, nil, err
		}
		ids = append(ids, taskID)
	}
	return ids, nil, nil
}

// runTask は working のタスク id の作業をして done にし、要望の完了を確かめる。
// Worker が質問を返したら記録して asking にする。作業に失敗したらタスクを failed にする。
func (r *Runner) runTask(id string) {
	task, err := r.tasks.Get(id)
	var questions []docs.Question
	if err == nil {
		questions, err = r.w.Work(r.ctx, task)
	}
	if err == nil && len(questions) > 0 {
		// 再開は AnswerTask から。
		err = r.tasks.AskQuestions(id, docs.StatusWorking, questions)
		if err == nil {
			return
		}
	}
	if err != nil {
		if r.ctx.Err() != nil {
			return // 終了のための中断。working のまま残し、次の起動で続ける
		}
		log.Printf("working %s: %v", id, err)
		if err := r.tasks.Fail(id, docs.StatusWorking, docs.StatusFailed, err.Error()); err != nil {
			log.Printf("working %s: mark as failed: %v", id, err)
		}
		return
	}
	if err := r.tasks.SetStatus(id, docs.StatusWorking, docs.StatusDone); err != nil {
		log.Printf("working %s: finish: %v", id, err)
		return
	}
	r.CheckRequestDone(task.Request)
	// このタスクに依存していたタスクを始められるようになったかもしれない。
	r.Schedule()
}
