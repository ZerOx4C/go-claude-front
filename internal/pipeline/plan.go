package pipeline

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math/rand/v2"
	"slices"
	"strings"
	"time"

	"go-claude-front/internal/docs"
)

// Draft は作るタスク1件の案。
type Draft struct {
	// Key は同じ Plan の中でこの案を指す名前。ほかの案の Depends に書く。
	Key   string
	Title string
	// Slug はファイル名に使う、内容を表す英語の短い名前。
	Slug string
	Body string
	// Repo は対象リポジトリの名前。タスクの対象は1つだけにする。
	Repo string
	// Difficulty は docs.DifficultyStandard か docs.DifficultyHard。
	Difficulty string
	// Depends は先に終えておくタスク。同じ Plan の案の Key か、すでにあるタスクの ID。
	Depends []string
}

// Change は今あるタスク1件の書き換え。ファイル名は変えないので、Draft の Key と Slug は使わない。
type Change struct {
	ID string
	Draft
}

// Plan は要望をどうタスクにするか。触れていないタスクはそのまま残す。
type Plan struct {
	// Questions は利用者に尋ねたいこと。あれば、ほかの項目は使わない。
	Questions []docs.Question
	Add       []Draft
	Change    []Change
	Delete    []string
	// Session は Planner が次の呼び出しで続きから始めるための値。要望に記録し、Input.Request.Session で渡す。
	Session string
}

// Input は Planner に渡すもの。
type Input struct {
	// Request は要望。Questions にはそれまでの質問と回答が入っている。
	// PendingRevision() が空でなければ、その指示に沿って Tasks を直す。空なら、初めてタスクに分ける。
	Request docs.Detail
	// Tasks は要望の今のタスク。作った順。
	Tasks []docs.Detail
	// Others はほかの要望の、完了していないタスク。依存先に選べる。
	Others []docs.Item
}

// Planner は要望をタスクに分ける。承認待ちのタスクを修正指示に沿って直すのも受け持つ。
type Planner interface {
	Plan(ctx context.Context, in Input) (Plan, error)
}

// DummyPlanner は Claude を使わないときの Planner。画面の動きを確かめられるよう、決まった案を返す。
// 初めてなら、仮の質問をしてから、要望と同じ名前と本文のタスクを1件作る。依存先には、ほかの要望のタスクを1件選ぶ。
// 修正指示があれば、最初のタスクの本文に指示を書き足し、ほかにもタスクがあれば最後の1件を消し、無ければ1件足す。
type DummyPlanner struct {
	Delay time.Duration
}

// Plan は Delay だけ待って仮の案を返す。
func (d DummyPlanner) Plan(ctx context.Context, in Input) (Plan, error) {
	if err := sleep(ctx, d.Delay); err != nil {
		return Plan{}, err
	}
	const repo = "dummy-repo"
	req, revision := in.Request, in.Request.PendingRevision()
	if revision == "" {
		if len(req.Questions) == 0 {
			return Plan{Questions: dummyQuestions("タスクの分け方")}, nil
		}
		draft := Draft{Key: "1", Title: req.Title, Slug: "test-slug", Body: req.Body, Repo: repo, Difficulty: docs.DifficultyStandard}
		if len(in.Others) > 0 {
			draft.Depends = []string{in.Others[rand.IntN(len(in.Others))].ID}
		}
		return Plan{Add: []Draft{draft}}, nil
	}

	var plan Plan
	if len(in.Tasks) > 0 {
		t := in.Tasks[0]
		plan.Change = []Change{{ID: t.ID, Draft: Draft{
			Title: t.Title, Body: t.Body + "\n\n（仮の修正）" + revision, Repo: repo, Difficulty: t.Difficulty, Depends: t.Depends,
		}}}
	}
	if len(in.Tasks) > 1 {
		plan.Delete = []string{in.Tasks[len(in.Tasks)-1].ID}
	} else {
		plan.Add = []Draft{{Key: "1", Title: "（仮の追加）" + req.Title, Slug: "test-slug", Body: revision, Repo: repo, Difficulty: docs.DifficultyHard}}
	}
	return plan, nil
}

// runRequest は tasking の要望 id を Planner に渡し、返ってきた案をタスクに反映して、要望を review にする。
// 質問が返ってきたら記録して asking にする。再開は AnswerRequest から。
//
// 失敗したら理由を記録する。初めてのタスク化なら failed にし、やり直すときは最初から分け直す。
// 修正指示の反映なら review に戻す。タスクは残っているので、指示を出し直すことも、そのまま承認することもできる。
func (r *Runner) runRequest(id string) {
	req, err := r.requests.Get(id)
	if err != nil {
		log.Printf("tasking %s: %v", id, err)
		return
	}
	revising := req.PendingRevision() != ""
	asked, err := r.plan(req, revising)
	if err == nil {
		if asked {
			return
		}
		if err := r.requests.FinishTasking(id); err != nil {
			log.Printf("tasking %s: finish: %v", id, err)
		}
		return
	}
	if r.ctx.Err() != nil {
		return // 終了のための中断。tasking のまま残し、次の起動で続ける
	}

	log.Printf("tasking %s: %v", id, err)
	to, reason := docs.StatusFailed, "タスクに分けられませんでした: "
	if revising {
		to, reason = docs.StatusReview, "タスクを修正できませんでした: "
	}
	// 反映できなかった案が残っている会話は続けず、次は今のタスクを渡して始め直す。
	if err := r.requests.SetSession(id, ""); err != nil {
		log.Printf("tasking %s: clear session: %v", id, err)
	}
	if err := r.requests.Fail(id, docs.StatusTasking, to, reason+err.Error()); err != nil {
		log.Printf("tasking %s: record failure: %v", id, err)
	}
}

// plan は Planner の案をタスクに反映する。質問を記録して asking にしたら true を返す。
func (r *Runner) plan(req docs.Detail, revising bool) (asked bool, err error) {
	in := Input{Request: req}
	list, err := r.tasks.List()
	if err != nil {
		return false, fmt.Errorf("タスクの一覧を読めませんでした: %w", err)
	}
	for _, t := range slices.Backward(list) {
		switch {
		case t.Request != req.ID:
			if t.Status != docs.StatusDone {
				in.Others = append(in.Others, t)
			}
		case revising:
			d, err := r.tasks.Get(t.ID)
			if err != nil {
				return false, fmt.Errorf("タスクを読めませんでした: %w", err)
			}
			in.Tasks = append(in.Tasks, d)
		default:
			// 前回の起動で、タスクを作っている途中で止まっていた。そろっているか分からないので作り直す。
			r.discard([]string{t.ID})
		}
	}

	plan, err := r.p.Plan(r.ctx, in)
	if err != nil {
		return false, err
	}
	if err := r.requests.SetSession(req.ID, plan.Session); err != nil {
		return false, err
	}
	if len(plan.Questions) > 0 {
		return true, r.requests.AskQuestions(req.ID, docs.StatusTasking, plan.Questions)
	}
	if len(plan.Add)+len(plan.Change)+len(plan.Delete) == 0 {
		return false, errors.New("タスクの案が空でした")
	}
	if err := checkPlan(plan, in); err != nil {
		return false, err
	}
	return false, r.apply(req.ID, plan, in.Tasks)
}

// checkPlan は案をそのまま反映してよいかを確かめる。ほかの要望のタスクには触れさせず、依存関係は循環させない。
func checkPlan(plan Plan, in Input) error {
	depends := map[string][]string{} // 反映したあとの依存関係。新しい案は Key、今あるタスクは ID で指す
	own := map[string]bool{}
	for _, t := range in.Others {
		depends[t.ID] = t.Depends
	}
	for _, t := range in.Tasks {
		depends[t.ID] = t.Depends
		own[t.ID] = true
	}
	changed := map[string]bool{}
	for _, c := range plan.Change {
		if !own[c.ID] {
			return fmt.Errorf("この要望に無いタスクを変えようとしました: %s", c.ID)
		}
		if changed[c.ID] || slices.Contains(plan.Delete, c.ID) {
			return fmt.Errorf("同じタスクを重ねて変えようとしました: %s", c.ID)
		}
		changed[c.ID] = true
		depends[c.ID] = c.Depends
	}
	for _, id := range plan.Delete {
		if !own[id] {
			return fmt.Errorf("この要望に無いタスクを消そうとしました: %s", id)
		}
	}
	for _, d := range plan.Add {
		if _, dup := depends[d.Key]; dup || d.Key == "" {
			return fmt.Errorf("タスクの案の key が重なっているか空です: %q", d.Key)
		}
		depends[d.Key] = d.Depends
	}

	drafts := slices.Clone(plan.Add)
	for _, c := range plan.Change {
		drafts = append(drafts, c.Draft)
	}
	for _, d := range drafts {
		if strings.TrimSpace(d.Title) == "" {
			return errors.New("名前の無いタスクの案がありました")
		}
		for _, dep := range d.Depends {
			if _, ok := depends[dep]; !ok {
				return fmt.Errorf("タスク「%s」の依存先が見つかりません: %s", d.Title, dep)
			}
		}
	}

	// 深さ優先でたどり、たどっている途中のタスクに戻ってきたら循環している。
	const visiting, done = 1, 2
	state := map[string]int{}
	var visit func(id string) bool
	visit = func(id string) bool {
		switch state[id] {
		case visiting:
			return false
		case done:
			return true
		}
		state[id] = visiting
		for _, dep := range depends[id] {
			if !visit(dep) {
				return false
			}
		}
		state[id] = done
		return true
	}
	for id := range depends {
		if !visit(id) {
			return errors.New("タスクの依存関係が循環しています")
		}
	}
	return nil
}

// apply は確かめた案 plan を要望 requestID のタスク tasks に反映し、対象リポジトリを要望に記録する。
// 途中で失敗したら、足したタスクは消す。
func (r *Runner) apply(requestID string, plan Plan, tasks []docs.Detail) (err error) {
	ids := map[string]string{} // 案の Key から、作ったタスクの ID
	defer func() {
		if err != nil {
			for _, id := range ids {
				r.discard([]string{id})
			}
		}
	}()
	// 失敗しやすい追加を先にする。失敗しても、足したものを消せば元に戻る。
	for _, d := range plan.Add {
		t, err := r.tasks.Propose(d.Title, d.Slug, d.Body, append([]docs.Field{{Key: "request", Value: requestID}}, draftFields(d)...)...)
		if err != nil {
			return fmt.Errorf("タスクを保存できませんでした: %w", err)
		}
		ids[d.Key] = t.ID
	}
	// ignoreGone は、案を待つあいだに利用者が消したタスクを飛ばす。
	ignoreGone := func(err error) error {
		if errors.Is(err, docs.ErrNotFound) {
			return nil
		}
		return err
	}
	for _, c := range plan.Change {
		if err := ignoreGone(r.tasks.Rewrite(c.ID, c.Title, c.Body, draftFields(c.Draft)...)); err != nil {
			return fmt.Errorf("タスクを書き換えられませんでした: %w", err)
		}
	}
	for _, id := range plan.Delete {
		if err := ignoreGone(r.tasks.Delete(id)); err != nil {
			return fmt.Errorf("タスクを消せませんでした: %w", err)
		}
	}

	// 依存先は、足したタスクの ID が決まってから記録する。消したタスクは依存先から外す。
	depends := map[string][]string{}
	for _, t := range tasks {
		depends[t.ID] = t.Depends
	}
	for _, c := range plan.Change {
		depends[c.ID] = c.Depends
	}
	for _, d := range plan.Add {
		depends[ids[d.Key]] = d.Depends
	}
	for id, deps := range depends {
		if slices.Contains(plan.Delete, id) {
			continue
		}
		var resolved []string
		for _, dep := range deps {
			if added, ok := ids[dep]; ok {
				dep = added
			}
			if !slices.Contains(plan.Delete, dep) && !slices.Contains(resolved, dep) {
				resolved = append(resolved, dep)
			}
		}
		if err := ignoreGone(r.tasks.SetDepends(id, resolved)); err != nil {
			return fmt.Errorf("依存関係を記録できませんでした: %w", err)
		}
	}

	// 要望の対象リポジトリは、タスクの対象を合わせたものにする。
	now, err := r.tasksOf(requestID)
	if err != nil {
		return err
	}
	var repos []string
	for _, t := range now {
		for _, repo := range t.Repos {
			if !slices.Contains(repos, repo) {
				repos = append(repos, repo)
			}
		}
	}
	if err := r.requests.SetRepos(requestID, repos); err != nil {
		return fmt.Errorf("対象リポジトリを記録できませんでした: %w", err)
	}
	return nil
}

// draftFields は案のうち、フロントマターに記録する項目を返す。値が空の項目は記録されない。
func draftFields(d Draft) []docs.Field {
	repos := docs.Field{Key: "repos"}
	if d.Repo != "" {
		repos = docs.ReposField(d.Repo)
	}
	return []docs.Field{repos, {Key: "difficulty", Value: d.Difficulty}}
}

// discard は作りかけのタスクを消す。
func (r *Runner) discard(taskIDs []string) {
	for _, id := range taskIDs {
		if err := r.tasks.Delete(id); err != nil {
			log.Printf("discard task %s: %v", id, err)
		}
	}
}

// ReviseRequest は承認待ちの要望 id に修正指示 text を記録し、タスクを直し始める。直し終わりは待たない。
func (r *Runner) ReviseRequest(id, text string) error {
	if err := r.requests.RequestRevision(id, text); err != nil {
		return err
	}
	r.goRun(id, r.runRequest)
	return nil
}

// ErrNoTasks はタスクが1件も無い要望を承認しようとしたときのエラー。
var ErrNoTasks = errors.New("no tasks")

// Approve は承認待ちの要望 id を tasked にし、そのタスクを open にする。再生モードなら、始められるタスクを始める。
func (r *Runner) Approve(id string) error {
	tasks, err := r.tasksOf(id)
	if err != nil {
		return err
	}
	if len(tasks) == 0 {
		return ErrNoTasks
	}
	// 要望を先に進める。タスクを open にする途中で止まったら、次の起動の Resume で続ける。
	if err := r.requests.SetStatus(id, docs.StatusReview, docs.StatusTasked); err != nil {
		return err
	}
	if err := r.openTasks(id); err != nil {
		return err
	}
	r.Schedule()
	return nil
}

// openTasks は要望 requestID の承認待ちのタスクを open にする。
func (r *Runner) openTasks(requestID string) error {
	tasks, err := r.tasksOf(requestID)
	if err != nil {
		return err
	}
	for _, t := range tasks {
		if t.Status != docs.StatusReview {
			continue
		}
		// 承認と同時に消されたタスクは飛ばす。
		if err := r.tasks.SetStatus(t.ID, docs.StatusReview, docs.StatusOpen); err != nil && !errors.Is(err, docs.ErrNotFound) {
			return err
		}
	}
	return nil
}

// tasksOf は要望 requestID のタスクを作った順に返す。
func (r *Runner) tasksOf(requestID string) ([]docs.Item, error) {
	list, err := r.tasks.List()
	if err != nil {
		return nil, fmt.Errorf("タスクの一覧を読めませんでした: %w", err)
	}
	var tasks []docs.Item
	for _, t := range slices.Backward(list) {
		if t.Request == requestID {
			tasks = append(tasks, t)
		}
	}
	return tasks, nil
}
