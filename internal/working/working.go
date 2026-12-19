// Package working は、承認されたタスクを Claude に実装させ、別の会話で検証させて、main に取り込む。
//
// タスクごとに作業フォルダ(git worktree)とブランチを作り、実装 → 検証 → 取り込みの順に進める。
// 検証で不合格になるか、main への rebase で衝突したら、指摘を渡して実装の会話を続けさせる。
// どこまで終えたかは文書の checkpoint に残し、質問への回答や再起動のあとで続きから進める。
package working

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"go-claude-front/internal/ask"
	"go-claude-front/internal/attach"
	"go-claude-front/internal/claude"
	"go-claude-front/internal/docs"
	"go-claude-front/internal/gitwork"
)

const (
	// maxRejects は、1回の作業で検証に不合格になってよい回数。これに届いたら失敗にする。
	maxRejects = 3
	// maxImplements は、1回の作業で実装の会話を呼ぶ回数の上限。衝突などが続いても終わるようにする。
	maxImplements = 8
)

// Runner は claude を1回呼ぶ。*claude.Client が満たす。
type Runner interface {
	Run(ctx context.Context, req claude.Request, out any) (claude.Result, error)
}

// Store は作業の途中経過をタスクの文書に残す。*docs.Store が満たす。
type Store interface {
	SetSession(id, session string) error
	SetCheckpoint(id, checkpoint string) error
	AddReport(id string, r docs.Report) error
}

// Requests はタスクの元の要望を読む。添付をたどるのに使う。*docs.Store が満たす。
type Requests interface {
	Get(id string) (docs.Detail, error)
}

// Models は役割ごとのモデル。
type Models struct {
	// Standard と Hard は、難度が標準のタスクと難しいタスクを実装するモデル。
	Standard, Hard string
	// Verify と VerifyHard は、難度が標準のタスクと難しいタスクを検証するモデル。
	Verify, VerifyHard string
}

// Worker は Claude に作業させる pipeline.Worker。New で作る。
type Worker struct {
	runner   Runner
	store    Store
	requests Requests
	models   Models
	// workspace はリポジトリを並べて置いているフォルダ。worktrees は作業フォルダを置くフォルダ。
	// screenshots は検証で撮った画像を、タスクごとのフォルダに分けて置くフォルダ。
	workspace, worktrees, screenshots string

	mu sync.Mutex
	// locks はリポジトリごとの鍵。worktree の追加や取り込みを、同じリポジトリで同時に行わない。
	locks map[string]*sync.Mutex
}

// New は Worker を返す。
func New(runner Runner, store Store, requests Requests, models Models, workspace, worktrees, screenshots string) (*Worker, error) {
	workspace, err := filepath.Abs(workspace)
	if err != nil {
		return nil, err
	}
	worktrees, err = filepath.Abs(worktrees)
	if err != nil {
		return nil, err
	}
	screenshots, err = filepath.Abs(screenshots)
	if err != nil {
		return nil, err
	}
	return &Worker{runner: runner, store: store, requests: requests, models: models, workspace: workspace, worktrees: worktrees, screenshots: screenshots, locks: map[string]*sync.Mutex{}}, nil
}

// lock はリポジトリ repo の鍵をかけ、外す関数を返す。
func (w *Worker) lock(repo string) func() {
	w.mu.Lock()
	l := w.locks[repo]
	if l == nil {
		l = &sync.Mutex{}
		w.locks[repo] = l
	}
	w.mu.Unlock()
	l.Lock()
	return l.Unlock
}

// tree はタスクの作業フォルダの情報を返す。
func (w *Worker) tree(ctx context.Context, task docs.Detail) (gitwork.Tree, error) {
	if len(task.Repos) != 1 {
		return gitwork.Tree{}, errors.New("対象リポジトリが1つに決まっていません")
	}
	name := task.Repos[0]
	repo := filepath.Join(w.workspace, name)
	// 名前だけを受け付け、ワークスペースの直下のほかを指せないようにする。
	if _, err := os.Stat(filepath.Join(repo, ".git")); err != nil || filepath.Dir(repo) != w.workspace {
		return gitwork.Tree{}, fmt.Errorf("対象リポジトリがありません: %s", name)
	}
	return gitwork.New(ctx, repo, filepath.Join(w.worktrees, name, task.ID), "work/"+task.ID)
}

// attachments はタスクの元の要望の添付を返す。要望が無くなっていれば、添付も無いものとする。
func (w *Worker) attachments(task docs.Detail) ([]docs.Attachment, error) {
	if task.Request == "" {
		return nil, nil
	}
	req, err := w.requests.Get(task.Request)
	if errors.Is(err, docs.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("元の要望の添付を読めませんでした: %w", err)
	}
	return req.Attachments, nil
}

// 作業の段階。checkpoint には「次の段階 終えた時点のコミット」の形で記録する。空なら実装から始める。
const (
	stageImplement = ""
	stageVerify    = "verify"
	stageMerge     = "merge"
)

// job はタスク1件の作業の途中の状態。
type job struct {
	*Worker
	task docs.Detail
	tree gitwork.Tree
	// files は元の要望の添付。
	files []docs.Attachment
	// session は実装の会話の ID。
	session string
	// answered は、質問への回答を実装の会話に渡し終えたら true。
	answered bool
	// feedback は実装の会話に渡す、検証の指摘や直してほしいこと。
	feedback string
}

// Work はタスクを実装、検証して main に取り込む。利用者に尋ねることがあれば質問を返す。
func (w *Worker) Work(ctx context.Context, task docs.Detail) ([]docs.Question, error) {
	tree, err := w.tree(ctx, task)
	if err != nil {
		return nil, err
	}
	stage, commit, _ := strings.Cut(task.Checkpoint, " ")
	if stage == stageMerge && tree.Merged(ctx, commit) {
		// 取り込んだあと、完了を記録する前に止まっていた。
		w.cleanup(ctx, tree)
		return nil, nil
	}
	files, err := w.attachments(task)
	if err != nil {
		return nil, err
	}
	unlock := w.lock(tree.Repo)
	err = tree.Open(ctx)
	unlock()
	if err != nil {
		return nil, fmt.Errorf("作業フォルダを用意できませんでした: %w", err)
	}
	head, err := tree.Head(ctx)
	if err != nil {
		return nil, err
	}
	if head != commit {
		stage = stageImplement
	}

	j := &job{Worker: w, task: task, tree: tree, files: files, session: task.Session}
	if n := len(task.Reports); n > 0 && task.Reports[n-1].Role == docs.RoleVerify && !task.Reports[n-1].Passed {
		j.feedback = rejected(task.Reports[n-1].Text)
	}
	implements, rejects := 0, 0
	for {
		switch stage {
		case stageImplement:
			if implements++; implements > maxImplements {
				return nil, errors.New("実装のやり直しが続いたので止めました")
			}
			questions, done, err := j.implement(ctx)
			if err != nil || len(questions) > 0 {
				return questions, err
			}
			if done {
				stage = stageVerify
			}

		case stageVerify:
			commit, err = j.rebase(ctx)
			var conflict gitwork.ConflictError
			if errors.As(err, &conflict) {
				j.feedback = fmt.Sprintf("%[1]s に rebase すると衝突します(衝突するファイル: %[2]s)。作業フォルダで git rebase %[1]s を行い、両方の変更の意図を残して衝突を解消してください。",
					tree.Main, strings.Join(conflict.Files, "、"))
				stage = stageImplement
				continue
			}
			if err != nil {
				return nil, err
			}
			a, err := j.verify(ctx, commit)
			if err != nil || len(a.Questions) > 0 {
				return a.Questions, err
			}
			if err := w.store.AddReport(task.ID, docs.Report{Role: docs.RoleVerify, Passed: a.Passed, Text: a.Report}); err != nil {
				return nil, err
			}
			stage = stageMerge
			if !a.Passed {
				stage = stageImplement
				j.feedback = rejected(a.Report)
				rejects++
			}
			if err := j.save(stage, commit); err != nil {
				return nil, err
			}
			if rejects >= maxRejects {
				return nil, fmt.Errorf("検証で%d回不合格になりました", rejects)
			}

		case stageMerge:
			unlock := w.lock(tree.Repo)
			err := tree.Merge(ctx, commit)
			unlock()
			if errors.Is(err, gitwork.ErrMainMoved) {
				// 検証のあとでほかの変更が入ったので、合わせた状態で検証し直す。
				stage = stageVerify
				continue
			}
			if err != nil {
				return nil, err
			}
			w.cleanup(ctx, tree)
			return nil, nil

		default:
			return nil, fmt.Errorf("checkpoint を読めません: %q", task.Checkpoint)
		}
	}
}

// Discard は消したタスクの作業フォルダを片付ける。取り込んでいないコミットのあるブランチは残す。
func (w *Worker) Discard(ctx context.Context, task docs.Detail) {
	// リポジトリが無くなっていれば、片付けるものも無い。
	if tree, err := w.tree(ctx, task); err == nil {
		w.cleanup(ctx, tree)
	}
}

// cleanup は作業フォルダを消す。消せなくても作業は失敗にせず、ログに残す。
// 終えたタスクを片付ける機会はほかに無いので、ctx が終わっていても消す。
func (w *Worker) cleanup(ctx context.Context, tree gitwork.Tree) {
	defer w.lock(tree.Repo)()
	if err := tree.Remove(context.WithoutCancel(ctx)); err != nil {
		log.Printf("working: remove %s: %v", tree.Dir, err)
	}
}

// save は次の段階と、終えた時点のコミットを記録する。
func (j *job) save(stage, commit string) error {
	checkpoint := ""
	if stage != stageImplement {
		checkpoint = stage + " " + commit
	}
	return j.store.SetCheckpoint(j.task.ID, checkpoint)
}

// rebase は main の最新の変更の上に移し、検証するコミットを返す。
func (j *job) rebase(ctx context.Context) (string, error) {
	unlock := j.lock(j.tree.Repo)
	err := j.tree.Rebase(ctx)
	unlock()
	if err != nil {
		return "", err
	}
	commit, err := j.tree.Head(ctx)
	if err != nil {
		return "", err
	}
	return commit, j.save(stageVerify, commit)
}

// implementAnswer は実装の答え。
type implementAnswer struct {
	Questions []docs.Question `json:"questions"`
	Report    string          `json:"report"`
}

// implement は実装の会話を1回進める。検証に進めるなら true を返す。
func (j *job) implement(ctx context.Context) ([]docs.Question, bool, error) {
	model := j.models.Standard
	if j.task.Difficulty == docs.DifficultyHard {
		model = j.models.Hard
	}
	schema, err := json.Marshal(ask.Object(map[string]any{"questions": ask.Schema(), "report": map[string]any{"type": "string"}}))
	if err != nil {
		return nil, false, err
	}
	req := claude.Request{
		Label: "implement", Doc: j.task.ID, Model: model, System: attach.System(implementSystem, implementAttachRules, j.files), Schema: string(schema), Dir: j.tree.Dir,
		Tools: []string{"Read", "Edit", "Write", "Grep", "Glob", "Bash"}, Write: true, Keep: true,
		AddDirs: attach.Dirs(j.files), Resume: j.session,
	}
	var out implementAnswer
	var res claude.Result
	if req.Resume != "" {
		req.Prompt = j.prompt(false)
		res, err = j.runner.Run(ctx, req, &out)
	}
	if req.Resume == "" || claude.IsSessionNotFound(err) {
		req.Resume, req.Prompt, out = "", j.prompt(true), implementAnswer{}
		res, err = j.runner.Run(ctx, req, &out)
	}
	if err != nil {
		return nil, false, err
	}
	j.answered, j.feedback = true, ""
	if res.SessionID != j.session {
		j.session = res.SessionID
		if err := j.store.SetSession(j.task.ID, j.session); err != nil {
			return nil, false, err
		}
	}
	if len(out.Questions) > 0 {
		return ask.Clean(out.Questions), false, nil
	}

	commit, err := j.tree.Head(ctx)
	if err != nil {
		return nil, false, err
	}
	left, err := j.tree.Uncommitted(ctx)
	if err != nil {
		return nil, false, err
	}
	if left != "" {
		j.feedback = "コミットしていないファイルが残っています。要るものはコミットし、要らないものは消してください。report は前の答えの内容も含めて書き直してください。\n\n" + left
		return nil, false, nil
	}
	if err := j.store.AddReport(j.task.ID, docs.Report{Role: docs.RoleImplement, Text: out.Report}); err != nil {
		return nil, false, err
	}
	return nil, true, j.save(stageVerify, commit)
}

// prompt は実装の依頼文を返す。full が false なら、前の会話にあるタスクを省く。
func (j *job) prompt(full bool) string {
	var b strings.Builder
	if full {
		fmt.Fprintf(&b, "取り込む先のブランチ: %s\n\n# タスク\n\n<task>\n# %s\n\n%s\n</task>\n", j.tree.Main, j.task.Title, j.task.Body)
	}
	attach.Write(&b, j.files)
	if full || !j.answered {
		ask.WriteAnswers(&b, j.task.Questions)
	}
	if j.feedback != "" {
		fmt.Fprintf(&b, "\n# 直してほしいこと\n\n%s\n", j.feedback)
	}
	if !full {
		b.WriteString("\n続けてください。\n")
	}
	return b.String()
}

func rejected(report string) string {
	return "検証で不合格になりました。指摘は次のとおりです。\n\n<review>\n" + report + "\n</review>"
}

// verifyAnswer は検証の答え。
type verifyAnswer struct {
	Passed    bool            `json:"passed"`
	Questions []docs.Question `json:"questions"`
	Report    string          `json:"report"`
}

// verify はコミット commit を、実装とは別の新しい会話で検証する。終わったら、作業フォルダを commit の状態に戻す。
func (j *job) verify(ctx context.Context, commit string) (verifyAnswer, error) {
	schema, err := json.Marshal(ask.Object(map[string]any{
		"passed": map[string]any{"type": "boolean"}, "questions": ask.Schema(), "report": map[string]any{"type": "string"},
	}))
	if err != nil {
		return verifyAnswer{}, err
	}
	// 前の検証が途中で止まって残した画像を、今回のものと取り違えさせない。
	shots := filepath.Join(j.screenshots, j.task.ID)
	if err := os.RemoveAll(shots); err != nil {
		return verifyAnswer{}, err
	}
	if err := os.MkdirAll(shots, 0o755); err != nil {
		return verifyAnswer{}, err
	}
	defer func() {
		if err := os.RemoveAll(shots); err != nil {
			log.Printf("working: remove %s: %v", shots, err)
		}
	}()
	var b strings.Builder
	fmt.Fprintf(&b, "基準のブランチ: %s\n画像フォルダ: %s\n\n# タスク\n\n<task>\n# %s\n\n%s\n</task>\n", j.tree.Main, filepath.ToSlash(shots), j.task.Title, j.task.Body)
	attach.Write(&b, j.files)
	ask.WriteAnswers(&b, j.task.Questions)
	model := j.models.Verify
	if j.task.Difficulty == docs.DifficultyHard {
		model = j.models.VerifyHard
	}
	var out verifyAnswer
	_, err = j.runner.Run(ctx, claude.Request{
		Label: "verify", Doc: j.task.ID, Model: model, System: attach.System(verifySystem, verifyAttachRules, j.files), Schema: string(schema), Dir: j.tree.Dir, Prompt: b.String(),
		Tools: []string{"Read", "Grep", "Glob", "Bash"}, Write: true, AddDirs: append([]string{shots}, attach.Dirs(j.files)...),
	}, &out)
	if err != nil {
		return verifyAnswer{}, err
	}
	out.Questions = ask.Clean(out.Questions)
	// 検証で書き換えたものを、取り込みや次の実装に混ぜない。
	return out, j.tree.Reset(ctx, commit)
}
