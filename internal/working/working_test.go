package working

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go-claude-front/internal/claude"
	"go-claude-front/internal/docs"
)

// step は claude の呼び出し1回の代わり。作業フォルダ dir で何かをして、答えの JSON を返す。
type step func(req claude.Request) (string, error)

type fakeRunner struct {
	t     *testing.T
	steps []step
	reqs  []claude.Request
}

func (f *fakeRunner) Run(_ context.Context, req claude.Request, out any) (claude.Result, error) {
	f.reqs = append(f.reqs, req)
	if len(f.steps) == 0 {
		f.t.Fatalf("unexpected call: %s\n%s", req.Label, req.Prompt)
	}
	s := f.steps[0]
	f.steps = f.steps[1:]
	answer, err := s(req)
	if err != nil {
		return claude.Result{}, err
	}
	session := req.Resume
	if session == "" {
		session = "s-" + req.Label
	}
	return claude.Result{SessionID: session}, json.Unmarshal([]byte(answer), out)
}

// labels は呼び出しの順番を返す。
func (f *fakeRunner) labels() string {
	var l []string
	for _, r := range f.reqs {
		l = append(l, r.Label)
	}
	return strings.Join(l, " ")
}

type env struct {
	t     *testing.T
	repo  string
	store *docs.Store
	// requests は元の要望の Store。
	requests *docs.Store
	id       string
	f        *fakeRunner
	w        *Worker
}

func setup(t *testing.T, steps ...step) *env {
	t.Helper()
	// 利用者の git の設定に左右されないようにする。
	for k, v := range map[string]string{"GIT_CONFIG_GLOBAL": os.DevNull, "GIT_CONFIG_NOSYSTEM": "1",
		"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@example.com", "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@example.com"} {
		t.Setenv(k, v)
	}
	dir := t.TempDir()
	e := &env{t: t, repo: filepath.Join(dir, "ws", "repo-a"), store: docs.NewStore(filepath.Join(dir, "tasks")),
		requests: docs.NewStoreWithAttachments(filepath.Join(dir, "requests"), filepath.Join(dir, "attachments"))}
	if err := os.MkdirAll(e.repo, 0o755); err != nil {
		t.Fatal(err)
	}
	e.git(e.repo, "init", "-q", "-b", "main")
	e.commit(e.repo, "a.txt", "0\n")
	it, err := e.store.Add("X を足す", "add-x", "X の本文", docs.ReposField("repo-a"), docs.Field{Key: "difficulty", Value: docs.DifficultyStandard})
	if err != nil {
		t.Fatal(err)
	}
	e.id = it.ID
	e.f = &fakeRunner{t: t, steps: steps}
	e.w, err = New(e.f, e.store, e.requests, Models{Standard: "std", Hard: "hard", Verify: "ver", VerifyHard: "verhard"}, filepath.Join(dir, "ws"), filepath.Join(dir, "wt"), filepath.Join(dir, "shots"))
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *env) git(dir string, args ...string) string {
	e.t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		e.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (e *env) write(dir, name, body string) {
	e.t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) commit(dir, name, body string) {
	e.t.Helper()
	e.write(dir, name, body)
	e.git(dir, "add", name)
	e.git(dir, "commit", "-q", "-m", "change "+name)
}

func (e *env) task() docs.Detail {
	e.t.Helper()
	d, err := e.store.Get(e.id)
	if err != nil {
		e.t.Fatal(err)
	}
	return d
}

func (e *env) work() ([]docs.Question, error) {
	return e.w.Work(context.Background(), e.task())
}

// mustFinish は作業が終わって main に取り込まれ、作業フォルダとブランチが片付いたことを確かめる。
func (e *env) mustFinish(file, body string) {
	e.t.Helper()
	if qs, err := e.work(); err != nil || len(qs) > 0 {
		e.t.Fatalf("work = %v, %v", qs, err)
	}
	if data, _ := os.ReadFile(filepath.Join(e.repo, file)); strings.ReplaceAll(string(data), "\r\n", "\n") != body {
		e.t.Errorf("%s = %q", file, data)
	}
	if b := e.git(e.repo, "branch", "--format=%(refname:short)"); b != "main" {
		e.t.Errorf("branches = %s", b)
	}
	if s := e.git(e.repo, "status", "--short"); s != "" {
		e.t.Errorf("status = %s", s)
	}
	if n := len(strings.Split(e.git(e.repo, "worktree", "list"), "\n")); n != 1 {
		e.t.Errorf("%d worktrees", n)
	}
}

const (
	implemented = `{"questions":[],"report":"足しました"}`
	passed      = `{"passed":true,"questions":[],"report":"動きました"}`
	failed      = `{"passed":false,"questions":[],"report":"動きません"}`
	asked       = `{"passed":false,"questions":[{"question":"どちら?","multiple":false,"options":["A","B","A"]}],"report":""}`
)

func reply(answer string) step {
	return func(claude.Request) (string, error) { return answer, nil }
}

// put は name を body にしてコミットし、実装を終えたと答える。
func (e *env) put(name, body string) step {
	return func(req claude.Request) (string, error) {
		e.commit(req.Dir, name, body)
		return implemented, nil
	}
}

func (e *env) answer() {
	e.t.Helper()
	// Runner が行うとおりに、質問中にしてから回答する。
	if err := e.store.AskQuestions(e.id, docs.StatusOpen, []docs.Question{{Text: "どちら?", Options: []string{"A", "B"}}}); err != nil {
		e.t.Fatal(err)
	}
	if _, err := e.store.Answer(e.id, map[int]docs.Answer{0: {Selected: []string{"B"}}}); err != nil {
		e.t.Fatal(err)
	}
}

func TestWork(t *testing.T) {
	e := setup(t)
	e.f.steps = []step{e.put("x.txt", "x\n"), reply(passed)}
	e.mustFinish("x.txt", "x\n")

	impl, ver := e.f.reqs[0], e.f.reqs[1]
	if impl.Model != "std" || !impl.Write || !impl.Keep || impl.Resume != "" || !strings.Contains(impl.Prompt, "X の本文") {
		t.Errorf("implement = %+v", impl)
	}
	if ver.Model != "ver" || ver.Resume != "" || ver.Keep || strings.Contains(strings.Join(ver.Tools, " "), "Edit") || !strings.Contains(ver.Prompt, "X の本文") {
		t.Errorf("verify = %+v", ver)
	}
	// 実装の報告は検証に見せない。
	if strings.Contains(ver.Prompt, "足しました") {
		t.Errorf("verify prompt = %s", ver.Prompt)
	}
	d := e.task()
	if len(d.Reports) != 2 || d.Reports[0] != (docs.Report{Role: docs.RoleImplement, Text: "足しました"}) || d.Reports[1] != (docs.Report{Role: docs.RoleVerify, Passed: true, Text: "動きました"}) || d.Body != "X の本文" {
		t.Errorf("task = %+v", d)
	}
	// 取り込んだあと、完了を記録する前に止まっていても、やり直さない。
	e.mustFinish("x.txt", "x\n")
}

func TestHardModel(t *testing.T) {
	e := setup(t)
	e.f.steps = []step{e.put("x.txt", "x\n"), reply(passed)}
	d := e.task()
	d.Difficulty = docs.DifficultyHard
	if _, err := e.w.Work(context.Background(), d); err != nil || len(e.f.reqs) != 2 || e.f.reqs[0].Model != "hard" || e.f.reqs[1].Model != "verhard" {
		t.Fatalf("reqs = %+v, %v", e.f.reqs, err)
	}
}

func TestImplementerAsks(t *testing.T) {
	e := setup(t, reply(`{"questions":[{"question":"どちら?","multiple":false,"options":["A","B","A"]}],"report":""}`))
	qs, err := e.work()
	if err != nil || len(qs) != 1 || len(qs[0].Options) != 2 {
		t.Fatalf("questions = %+v, %v", qs, err)
	}
	e.answer()
	e.f.steps = []step{e.put("x.txt", "x\n"), reply(passed)}
	e.mustFinish("x.txt", "x\n")
	// 会話を続け、渡し済みのタスクは省く。
	r := e.f.reqs[1]
	if r.Resume != "s-implement" || strings.Contains(r.Prompt, "X の本文") || !strings.Contains(r.Prompt, "回答: B") {
		t.Errorf("resume = %+v", r)
	}
	if !strings.Contains(e.f.reqs[2].Prompt, "回答: B") {
		t.Errorf("verify prompt = %s", e.f.reqs[2].Prompt)
	}
}

func TestVerifierAsks(t *testing.T) {
	e := setup(t)
	e.f.steps = []step{e.put("x.txt", "x\n"), reply(asked)}
	if qs, err := e.work(); err != nil || len(qs) != 1 {
		t.Fatalf("questions = %+v, %v", qs, err)
	}
	e.answer()
	// 実装からではなく、検証から続ける。
	e.f.steps = []step{reply(passed)}
	e.mustFinish("x.txt", "x\n")
	if l := e.f.labels(); l != "implement verify verify" {
		t.Errorf("calls = %s", l)
	}
}

func TestRejected(t *testing.T) {
	e := setup(t)
	e.f.steps = []step{
		e.put("x.txt", "bad\n"),
		func(req claude.Request) (string, error) {
			// 検証で書き換えたり足したりしたものは残さない。
			e.write(req.Dir, "x.txt", "scribble\n")
			e.write(req.Dir, "memo.txt", "memo\n")
			return failed, nil
		},
		e.put("x.txt", "good\n"), reply(passed),
	}
	e.mustFinish("x.txt", "good\n")
	if _, err := os.Stat(filepath.Join(e.repo, "memo.txt")); err == nil {
		t.Error("memo.txt should not be merged")
	}
	if r := e.f.reqs[2]; r.Resume != "s-implement" || !strings.Contains(r.Prompt, "動きません") {
		t.Errorf("retry = %+v", r)
	}
}

func TestRejectedTooOften(t *testing.T) {
	e := setup(t)
	e.f.steps = []step{e.put("x.txt", "1\n"), reply(failed), e.put("x.txt", "2\n"), reply(failed), e.put("x.txt", "3\n"), reply(failed)}
	if _, err := e.work(); err == nil || !strings.Contains(err.Error(), "不合格") {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(e.repo, "x.txt")); err == nil {
		t.Error("rejected change should not be merged")
	}
	// やり直すと、最後の指摘を渡して続ける。
	e.f.steps = []step{e.put("x.txt", "4\n"), reply(passed)}
	e.mustFinish("x.txt", "4\n")
	if r := e.f.reqs[6]; r.Resume != "s-implement" || !strings.Contains(r.Prompt, "動きません") {
		t.Errorf("retry = %+v", r)
	}
}

func TestUncommitted(t *testing.T) {
	e := setup(t)
	e.f.steps = []step{
		func(req claude.Request) (string, error) {
			e.write(req.Dir, "x.txt", "x\n")
			return implemented, nil
		},
		e.put("x.txt", "x\n"), reply(passed),
	}
	e.mustFinish("x.txt", "x\n")
	if p := e.f.reqs[1].Prompt; !strings.Contains(p, "x.txt") {
		t.Errorf("prompt = %s", p)
	}
}

func TestMainMoves(t *testing.T) {
	e := setup(t)
	e.f.steps = []step{
		e.put("x.txt", "x\n"),
		func(claude.Request) (string, error) {
			// 検証のあいだに main が進んだら、合わせた状態で検証し直す。
			e.commit(e.repo, "other.txt", "o\n")
			return passed, nil
		},
		func(req claude.Request) (string, error) {
			if _, err := os.Stat(filepath.Join(req.Dir, "other.txt")); err != nil {
				t.Error("second verification should include other.txt")
			}
			return passed, nil
		},
	}
	e.mustFinish("x.txt", "x\n")
	if l := e.f.labels(); l != "implement verify verify" {
		t.Errorf("calls = %s", l)
	}
}

func TestConflict(t *testing.T) {
	e := setup(t)
	e.f.steps = []step{
		func(req claude.Request) (string, error) {
			e.commit(req.Dir, "a.txt", "mine\n")
			e.commit(e.repo, "a.txt", "theirs\n")
			return implemented, nil
		},
		func(req claude.Request) (string, error) {
			if !strings.Contains(req.Prompt, "a.txt") {
				t.Errorf("prompt = %s", req.Prompt)
			}
			e.git(req.Dir, "reset", "-q", "--hard", "main")
			e.commit(req.Dir, "a.txt", "both\n")
			return implemented, nil
		},
		reply(passed),
	}
	e.mustFinish("a.txt", "both\n")
}

func TestMergeBlocked(t *testing.T) {
	e := setup(t)
	e.f.steps = []step{e.put("a.txt", "new\n"), reply(passed)}
	// 元のフォルダの書きかけの変更とぶつかるときは、上書きせずに失敗にする。
	e.write(e.repo, "a.txt", "draft\n")
	if _, err := e.work(); err == nil || !strings.Contains(err.Error(), "取り込めませんでした") {
		t.Fatalf("err = %v", err)
	}
	if data, _ := os.ReadFile(filepath.Join(e.repo, "a.txt")); string(data) != "draft\n" {
		t.Fatalf("draft = %q", data)
	}
	// 片付けてからやり直すと、Claude を呼ばずに取り込む。
	e.git(e.repo, "checkout", "a.txt")
	e.mustFinish("a.txt", "new\n")
}

func TestMergeWhileOtherBranchOpen(t *testing.T) {
	e := setup(t)
	e.f.steps = []step{e.put("x.txt", "x\n"), reply(passed)}
	e.git(e.repo, "checkout", "-q", "-b", "other")
	if _, err := e.work(); err != nil {
		t.Fatal(err)
	}
	if b := e.git(e.repo, "branch", "--show-current"); b != "other" {
		t.Errorf("branch = %s", b)
	}
	if got := e.git(e.repo, "show", "main:x.txt"); got != "x" {
		t.Errorf("x.txt = %q", got)
	}
}

func TestSessionLost(t *testing.T) {
	e := setup(t)
	if err := e.store.SetSession(e.id, "old"); err != nil {
		t.Fatal(err)
	}
	e.f.steps = []step{
		func(claude.Request) (string, error) {
			return "", errors.New("claude: exit status 1: No conversation found")
		},
		e.put("x.txt", "x\n"), reply(passed),
	}
	e.mustFinish("x.txt", "x\n")
	if r := e.f.reqs[1]; r.Resume != "" || !strings.Contains(r.Prompt, "X の本文") {
		t.Errorf("new session = %+v", r)
	}
}

func TestDiscard(t *testing.T) {
	e := setup(t)
	e.f.steps = []step{e.put("x.txt", "x\n"), func(claude.Request) (string, error) { return "", errors.New("boom") }}
	if _, err := e.work(); err == nil {
		t.Fatal("work should fail")
	}
	e.w.Discard(context.Background(), e.task())
	if n := len(strings.Split(e.git(e.repo, "worktree", "list"), "\n")); n != 1 {
		t.Errorf("%d worktrees", n)
	}
	// 取り込んでいないコミットは残す。
	if b := e.git(e.repo, "branch", "--format=%(refname:short)"); !strings.Contains(b, "work/"+e.id) {
		t.Errorf("branches = %s", b)
	}
}

func TestBadRepo(t *testing.T) {
	e := setup(t)
	for _, repos := range [][]string{nil, {"repo-a", "repo-b"}, {"none"}, {"../ws/repo-a/../../x"}, {".."}, {"."}} {
		d := e.task()
		d.Repos = repos
		if _, err := e.w.Work(context.Background(), d); err == nil {
			t.Errorf("%v should fail", repos)
		}
	}
}

func TestVerifyScreenshots(t *testing.T) {
	var shots string
	check := func(req claude.Request) (string, error) {
		if len(req.AddDirs) != 1 {
			t.Fatalf("AddDirs = %q", req.AddDirs)
		}
		shots = req.AddDirs[0]
		if files, err := os.ReadDir(shots); err != nil || len(files) != 0 {
			t.Errorf("screenshots = %v, %v", files, err)
		}
		if !strings.Contains(req.Prompt, filepath.ToSlash(shots)) {
			t.Errorf("prompt = %s", req.Prompt)
		}
		return passed, os.WriteFile(filepath.Join(shots, "a.png"), nil, 0o644)
	}
	var e *env
	e = setup(t, func(req claude.Request) (string, error) {
		e.commit(req.Dir, "a.txt", "1\n")
		return implemented, nil
	}, check)
	// 前の検証が残した画像は、始める前に消す。
	old := filepath.Join(e.w.screenshots, e.id)
	if err := os.MkdirAll(old, 0o755); err != nil {
		t.Fatal(err)
	}
	e.write(old, "old.png", "")
	e.mustFinish("a.txt", "1\n")
	if shots != old {
		t.Errorf("AddDirs = %q, want %q", shots, old)
	}
	if _, err := os.Stat(shots); !os.IsNotExist(err) {
		t.Errorf("screenshots remain: %v", err)
	}
}

// request は files を添付した要望を足し、その ID を返す。
func (e *env) request(files ...string) string {
	e.t.Helper()
	st := e.requests.NewStaging()
	defer st.Close()
	for _, name := range files {
		if err := st.Save(name, strings.NewReader("中身")); err != nil {
			e.t.Fatal(err)
		}
	}
	it, err := e.requests.AddWithFiles("要望", "req", "要望の本文", st)
	if err != nil {
		e.t.Fatal(err)
	}
	return it.ID
}

func TestAttachments(t *testing.T) {
	e := setup(t)
	e.request("other.txt") // ほかの要望の添付は見せない
	d := e.task()
	d.Request = e.request("logo.txt", "見本 1.txt")
	// 会話が消えていて始め直すとき、新しい会話、続き、検証のすべてに渡す。
	d.Session = "old"
	e.f.steps = []step{
		func(claude.Request) (string, error) { return "", errors.New("claude: No conversation found") },
		e.put("x.txt", "bad\n"), reply(failed), e.put("x.txt", "good\n"), reply(passed),
	}
	if _, err := e.w.Work(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	if l := e.f.labels(); l != "implement implement verify implement verify" {
		t.Fatalf("calls = %s", l)
	}
	req, err := e.requests.Get(d.Request)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(req.Attachments[0].Path)
	for i, r := range e.f.reqs {
		want := []string{dir}
		if r.Label == "verify" {
			want = []string{filepath.Join(e.w.screenshots, e.id), dir}
		}
		if !slices.Equal(r.AddDirs, want) {
			t.Errorf("%d: AddDirs = %q, want %q", i, r.AddDirs, want)
		}
		for _, a := range req.Attachments {
			if !strings.Contains(r.Prompt, "- "+filepath.ToSlash(a.Path)+" (") {
				t.Errorf("%d: prompt should list %s:\n%s", i, a.Path, r.Prompt)
			}
		}
		if strings.Contains(r.Prompt, "other.txt") || !strings.Contains(r.System, "# 添付ファイル") {
			t.Errorf("%d: req = %+v", i, r)
		}
	}
}

func TestWithoutAttachments(t *testing.T) {
	e := setup(t)
	for i, request := range []string{"", "20260101-000000-gone", e.request()} {
		e.f.reqs = nil
		e.f.steps = []step{e.put("x.txt", strings.Repeat("x", i+1)), reply(passed)}
		d := e.task()
		d.Request = request
		d.Checkpoint = ""
		if _, err := e.w.Work(context.Background(), d); err != nil {
			t.Fatal(err)
		}
		for _, r := range e.f.reqs {
			if strings.Contains(r.Prompt+r.System, "添付") {
				t.Errorf("%q: %s should not mention attachments", request, r.Label)
			}
		}
		if len(e.f.reqs[0].AddDirs) != 0 || len(e.f.reqs[1].AddDirs) != 1 {
			t.Errorf("%q: AddDirs = %q, %q", request, e.f.reqs[0].AddDirs, e.f.reqs[1].AddDirs)
		}
	}
}
