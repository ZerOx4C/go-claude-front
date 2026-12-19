// Package pipeline は要望をタスクに分ける処理と、タスクの作業を、画面の操作とは別に裏で進める。
//
// 要望のステータスは open → tasking → review → tasked → done、
// タスクのステータスは review → open → working → done と移る。
// 要望はタスクがすべて done になったら done にする。
// done の要望とタスクは、利用者が archived(アーカイブ済み)にできる。進行の管理では done と同じに扱う。
//
// タスクに分け終えた要望と、そのタスクは review(承認待ち)になる。利用者が承認すると tasked と open に進む。
// 修正指示はタスクごとに要望の文書へ書きためられ、まとめて反映を始めると要望を tasking に戻し、タスクを足す・書き換える・消すをしてから、もう一度 review にする。
//
// タスクは承認されても自動では始めない。再生モードのあいだだけ、依存先がすべて完了したタスクを始める。
// 一時停止モードでは新しく始めない(作業中のものは続ける)。起動したときは一時停止モード。
//
// 作業の途中でアプリが止まったタスクは、次の起動で interrupted(中断)にする。
// 中断のタスクは、再生モードのあいだに未着手のタスクと同じように拾うか、利用者が再開したときに、作業の続きから進める。
//
// タスク化や作業の途中で利用者の判断が要るときは、質問を文書に記録して asking にする。
// すべての質問に回答されたら tasking・working に戻し、回答の入った文書で処理をやり直す。
//
// タスク化や作業に失敗したら、理由を記録して failed にする。利用者がやり直すまで、再生モードでも始めない。
package pipeline

import (
	"context"
	"errors"
	"log"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"go-claude-front/internal/docs"
)

// Worker はタスクの作業をする。
// 利用者に尋ねたいことがあれば、作業を終える代わりに質問を返す。task.Questions にはそれまでの質問と回答が入っている。
type Worker interface {
	Work(ctx context.Context, task docs.Detail) ([]docs.Question, error)
}

// DummyWorker は Claude を使わない設定のときの、仮の Worker。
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
	p        Planner
	w        Worker
	done     func(id string) // テスト用。要望やタスク1件の処理が終わったら呼ぶ
	active   atomic.Int64    // 処理中の要望とタスクの数

	// mu は playing を守り、Schedule を1つずつ動かす。同じタスクを二重に始めないようにする。
	mu      sync.Mutex
	playing bool
}

// NewRunner は Runner を一時停止モードで返す。ctx が終わると進行中の処理をやめる。
// やめた要望は tasking のまま残り、次の起動の Resume で続ける。
// やめたタスクは working のまま残り、次の起動の Resume で interrupted にする。
func NewRunner(ctx context.Context, requests, tasks *docs.Store, p Planner, w Worker) *Runner {
	return &Runner{ctx: ctx, requests: requests, tasks: tasks, p: p, w: w, done: func(string) {}}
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

// Schedule は再生モードなら、未着手と中断のタスクのうち依存先がすべて完了したものを始める。中断のタスクは続きから進める。
// アーカイブ済みの依存先も完了したものとする。依存先が見つからない(削除された)ときは、完了したものとみなす。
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
	status := statusMap(list)
	// 古いものから始める。
	for _, t := range slices.Backward(list) {
		start := r.StartTask
		switch t.Status {
		case docs.StatusOpen:
		case docs.StatusInterrupted:
			start = r.ResumeTask
		default:
			continue
		}
		if !dependsFinished(t.Depends, status) {
			continue
		}
		if err := start(t.ID); err != nil && !errors.Is(err, docs.ErrStatusChanged) {
			log.Printf("schedule: start task %s: %v", t.ID, err)
		}
	}
}

func statusMap(list []docs.Item) map[string]string {
	status := map[string]string{}
	for _, t := range list {
		status[t.ID] = t.Status
	}
	return status
}

// dependsFinished は依存先がすべて完了(アーカイブ済み含む)かを返す。見つからない依存先は完了とみなす。
func dependsFinished(depends []string, status map[string]string) bool {
	for _, dep := range depends {
		if s, ok := status[dep]; ok && !docs.Finished(s) {
			return false
		}
	}
	return true
}

// ErrDependsNotFinished は、依存先に完了していないタスクがあって始められないことを表す。
var ErrDependsNotFinished = errors.New("依存先が完了していません")

// StartTaskManually は利用者が選んだタスク id を始める。一時停止モードでも始める。
// 失敗したタスクはやり直す。未着手のタスクは、依存先がすべて完了しているときだけ始める。
func (r *Runner) StartTaskManually(id string) error {
	t, err := r.tasks.Get(id)
	if err != nil {
		return err
	}
	if t.Status != docs.StatusOpen {
		return r.RetryTask(id)
	}
	list, err := r.tasks.List()
	if err != nil {
		return err
	}
	if !dependsFinished(t.Depends, statusMap(list)) {
		return ErrDependsNotFinished
	}
	return r.StartTask(id)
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

// ResumeTask は中断したタスク id の作業を続ける。RetryTask と同じく、一時停止モードでも始める。
// 依存先は、中断する前に始めたときに完了している。
func (r *Runner) ResumeTask(id string) error {
	if err := r.tasks.SetStatus(id, docs.StatusInterrupted, docs.StatusWorking); err != nil {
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

// Resume は起動したときに呼び、前回の終了で途中で止まったものを片付ける。
// 要望は、タスク化の途中(tasking)のものを続ける。
// タスクは、作業の途中(working)のものを続けずに中断(interrupted)にする。正常な終了か異常終了かは問わない。
// 質問中(asking)のまま、すべて回答済みになっているもの(回答の記録と再開のあいだで止まったもの)は、
// 要望なら再開し、タスクなら中断にする。未着手と中断のタスクは、再生モードにするまで始めない。
func (r *Runner) Resume() error {
	if err := r.resume(r.requests, docs.StatusTasking, func(id string) error {
		r.goRun(id, r.runRequest)
		return nil
	}); err != nil {
		return err
	}
	if err := r.resume(r.tasks, docs.StatusWorking, func(id string) error {
		return r.tasks.SetStatus(id, docs.StatusWorking, docs.StatusInterrupted)
	}); err != nil {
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

// resume は running のままの文書と、すべて回答済みの asking の文書(running に戻してから)を stopped に渡す。
func (r *Runner) resume(s *docs.Store, running string, stopped func(id string) error) error {
	list, err := s.List()
	if err != nil {
		return err
	}
	for _, it := range list {
		switch it.Status {
		case running:
			if err := stopped(it.ID); err != nil {
				return err
			}
		case docs.StatusAsking:
			d, err := s.Get(it.ID)
			if err != nil {
				return err
			}
			if docs.AllAnswered(d.Questions) {
				if err := s.SetStatus(it.ID, docs.StatusAsking, running); err != nil {
					return err
				}
				if err := stopped(it.ID); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// CheckRequestDone は要望 requestID のタスクがすべて完了(アーカイブ済みを含む)していれば、要望を done にする。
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
		if !docs.Finished(t.Status) {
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

// Active は処理中の要望とタスクの数を返す。順番を待っているものも数える。
func (r *Runner) Active() int { return int(r.active.Load()) }

// Wait は処理中のものがなくなるまで待つ。ctx が終わったら待つのをやめる。
// NewRunner に渡した ctx を終わらせたあと、子プロセスが止まるのを見届けてから終了するために使う。
func (r *Runner) Wait(ctx context.Context) {
	for r.Active() > 0 && sleep(ctx, 50*time.Millisecond) == nil {
	}
}

func (r *Runner) goRun(id string, run func(string)) {
	r.active.Add(1)
	go func() {
		defer r.done(id)
		defer r.active.Add(-1)
		run(id)
	}()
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
			return // 終了のための中断。working のまま残し、次の起動で interrupted にする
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
