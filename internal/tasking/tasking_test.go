package tasking

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go-claude-front/internal/claude"
	"go-claude-front/internal/docs"
	"go-claude-front/internal/pipeline"
)

// fakeRunner は呼ばれるたびに replies を順に返し、受け取った依頼を覚える。
type fakeRunner struct {
	replies []any // JSON の文字列か error
	reqs    []claude.Request
}

func (f *fakeRunner) Run(_ context.Context, req claude.Request, out any) (claude.Result, error) {
	f.reqs = append(f.reqs, req)
	r := f.replies[0]
	f.replies = f.replies[1:]
	if err, ok := r.(error); ok {
		return claude.Result{}, err
	}
	return claude.Result{SessionID: "new"}, json.Unmarshal([]byte(r.(string)), out)
}

// workspace は repo-a と repo-b の2つのリポジトリを置いたフォルダを作る。
func workspace(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for path, body := range map[string]string{
		"repo-a/.git/HEAD":   "",
		"repo-a/README.md":   "# A\n\n献立を作るアプリ。\n2行目\n",
		"repo-b/.git/HEAD":   "",
		"worktree/.git":      "gitdir: x",
		"plain-dir/file.txt": "",
	} {
		p := filepath.Join(dir, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

const oneTask = `{"questions":[],"add":[{"key":"t1","slug":"add-x","title":"X を足す","repo":"repo-a","difficulty":"hard","depends":["o1"],"body":"本文"}],"change":[{"id":"c1","title":"変更","repo":"repo-b","difficulty":"standard","depends":["t1"],"body":"変更後"}],"delete":["d1"]}`

func TestPlanFirst(t *testing.T) {
	f := &fakeRunner{replies: []any{oneTask}}
	dir := workspace(t)
	plan, err := Planner{Runner: f, Model: "opus", Workspace: dir}.Plan(context.Background(), pipeline.Input{
		Request: docs.Detail{Body: "X が欲しい"},
		Others:  []docs.Item{{ID: "o1", Title: "ほか", Repos: []string{"repo-b"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Add) != 1 || plan.Add[0].Key != "t1" || plan.Add[0].Slug != "add-x" || plan.Add[0].Repo != "repo-a" ||
		plan.Add[0].Difficulty != docs.DifficultyHard || !slices.Equal(plan.Add[0].Depends, []string{"o1"}) || plan.Add[0].Body != "本文" {
		t.Errorf("add = %+v", plan.Add)
	}
	if len(plan.Change) != 1 || plan.Change[0].ID != "c1" || plan.Change[0].Title != "変更" || !slices.Equal(plan.Delete, []string{"d1"}) || plan.Session != "new" {
		t.Errorf("plan = %+v", plan)
	}

	req := f.reqs[0]
	if req.Dir != dir || req.Resume != "" || !req.Keep || slices.Contains(req.Tools, "Bash") || slices.Contains(req.Tools, "Edit") {
		t.Errorf("req = %+v", req)
	}
	for _, want := range []string{"- repo-a: 献立を作るアプリ。\n", "- repo-b: 説明なし\n", "X が欲しい", "id: o1"} {
		if !strings.Contains(req.Prompt, want) {
			t.Errorf("prompt should contain %q:\n%s", want, req.Prompt)
		}
	}
	// 対象リポジトリは、置かれているものからだけ選ばせる。
	if !strings.Contains(req.Schema, `"enum":["repo-a","repo-b"]`) {
		t.Errorf("schema = %s", req.Schema)
	}
}

func TestPlanSelectedRepos(t *testing.T) {
	const heading = "# 利用者が選んだ対象リポジトリ\n\n"
	plan := func(d docs.Detail, replies ...any) []claude.Request {
		t.Helper()
		f := &fakeRunner{replies: replies}
		if _, err := (Planner{Runner: f, Workspace: workspace(t)}).Plan(context.Background(), pipeline.Input{Request: d}); err != nil {
			t.Fatal(err)
		}
		return f.reqs
	}
	d := docs.Detail{Item: docs.Item{Repos: []string{"repo-a", "repo-b"}}, Body: "X が欲しい"}
	req := plan(d, oneTask)[0]
	if !strings.Contains(req.Prompt, heading+"- repo-a\n- repo-b\n") || !strings.Contains(req.System, "利用者が選んだ対象リポジトリ") {
		t.Errorf("req = %+v", req)
	}
	// 選択は判断の材料なので、選べるリポジトリは絞らない。
	d.Repos = []string{"repo-b"}
	if req := plan(d, oneTask)[0]; !strings.Contains(req.Schema, `"enum":["repo-a","repo-b"]`) {
		t.Errorf("schema = %s", req.Schema)
	}
	if req := plan(docs.Detail{Body: "X が欲しい"}, oneTask)[0]; strings.Contains(req.Prompt, "利用者が選んだ") {
		t.Errorf("prompt = %s", req.Prompt)
	}

	// 修正指示の段階では、続きでも、会話が消えて始め直すときも書かない。
	d.Session, d.Revisions = "old", []docs.Revision{{Text: "指示"}}
	for _, r := range plan(d, errors.New("No conversation found"), oneTask) {
		if strings.Contains(r.Prompt, "利用者が選んだ") {
			t.Errorf("prompt = %s", r.Prompt)
		}
	}
}

func TestPlanQuestions(t *testing.T) {
	f := &fakeRunner{replies: []any{`{"questions":[{"question":"どちら?","multiple":true,"options":["A","B","A"]}],"add":[],"change":[],"delete":[]}`}}
	plan, err := Planner{Runner: f, Workspace: workspace(t)}.Plan(context.Background(), pipeline.Input{})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Questions) != 1 || plan.Questions[0].Text != "どちら?" || !plan.Questions[0].Multiple || !slices.Equal(plan.Questions[0].Options, []string{"A", "B"}) {
		t.Fatalf("questions = %+v", plan.Questions)
	}
}

func TestPlanResume(t *testing.T) {
	in := pipeline.Input{
		Request: docs.Detail{
			Body: "要望の本文", Session: "old",
			Questions: []docs.Question{{Text: "どちら?", Answer: &docs.Answer{Selected: []string{"A"}, Text: "補足"}}},
			Revisions: []docs.Revision{{Text: "前の指示", Applied: true}, {Text: "今の指示"}},
		},
		Tasks: []docs.Detail{{Item: docs.Item{ID: "c1", Title: "今のタスク"}, Body: "タスクの本文"}},
	}
	f := &fakeRunner{replies: []any{oneTask}}
	p := Planner{Runner: f, Workspace: workspace(t)}
	if _, err := p.Plan(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	// 続きなら、会話の中にあるものは渡し直さない。
	got := f.reqs[0]
	if got.Resume != "old" || strings.Contains(got.Prompt, "要望の本文") || strings.Contains(got.Prompt, "タスクの本文") || strings.Contains(got.Prompt, "前の指示") {
		t.Errorf("resume req = %+v", got)
	}
	for _, want := range []string{"回答: A / 補足", "今の指示", "id: c1"} {
		if !strings.Contains(got.Prompt, want) {
			t.Errorf("prompt should contain %q:\n%s", want, got.Prompt)
		}
	}

	// 会話が消えていたら、すべてを渡して始め直す。
	f = &fakeRunner{replies: []any{errors.New("claude: exit status 1: No conversation found with session ID: old"), oneTask}}
	p.Runner = f
	if plan, err := p.Plan(context.Background(), in); err != nil || plan.Session != "new" {
		t.Fatalf("plan = %+v, %v", plan, err)
	}
	got = f.reqs[1]
	if got.Resume != "" {
		t.Errorf("resume = %q", got.Resume)
	}
	for _, want := range []string{"要望の本文", "タスクの本文", "前の指示", "今の指示", "回答: A / 補足", "repo-a"} {
		if !strings.Contains(got.Prompt, want) {
			t.Errorf("prompt should contain %q:\n%s", want, got.Prompt)
		}
	}

	// ほかのエラーではやり直さない。
	f = &fakeRunner{replies: []any{errors.New("limit reached")}}
	p.Runner = f
	if _, err := p.Plan(context.Background(), in); err == nil || len(f.reqs) != 1 {
		t.Fatalf("err = %v, calls = %d", err, len(f.reqs))
	}
}

func TestPlanWithoutRepos(t *testing.T) {
	f := &fakeRunner{}
	if _, err := (Planner{Runner: f, Workspace: t.TempDir()}).Plan(context.Background(), pipeline.Input{}); err == nil || len(f.reqs) != 0 {
		t.Fatalf("err = %v, calls = %d", err, len(f.reqs))
	}
}

func TestPlanAttachments(t *testing.T) {
	dir := t.TempDir()
	store := docs.NewStoreWithAttachments(filepath.Join(dir, "requests"), filepath.Join(dir, "attachments"))
	staging := func(name string) *docs.Staging {
		st := store.NewStaging()
		t.Cleanup(st.Close)
		if err := st.Save(name, strings.NewReader("x")); err != nil {
			t.Fatal(err)
		}
		return st
	}
	it, err := store.AddWithFiles("要望", "req", "要望の本文", staging("old.txt"))
	if err != nil {
		t.Fatal(err)
	}
	ws := workspace(t)
	plan := func(replies ...any) []claude.Request {
		t.Helper()
		d, err := store.Get(it.ID)
		if err != nil {
			t.Fatal(err)
		}
		f := &fakeRunner{replies: replies}
		if _, err := (Planner{Runner: f, Workspace: ws}).Plan(context.Background(), pipeline.Input{Request: d}); err != nil {
			t.Fatal(err)
		}
		return f.reqs
	}
	attachDir := filepath.Join(dir, "attachments", it.ID)
	check := func(r claude.Request, resume, name string) {
		t.Helper()
		if r.Resume != resume || !slices.Equal(r.AddDirs, []string{attachDir}) || !strings.Contains(r.System, "# 添付ファイル") ||
			!strings.Contains(r.Prompt, "- "+filepath.ToSlash(filepath.Join(attachDir, name))+" (テキスト、1 バイト)\n") {
			t.Errorf("req = %+v", r)
		}
	}
	check(plan(oneTask)[0], "", "old.txt")

	// 失敗したあとに添付を入れ替えたら、続きの会話にも、会話が消えて始め直すときにも、今の一覧を渡す。
	if err := store.SetSession(it.ID, "s"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateWithFiles(it.ID, "要望", "要望の本文", []string{"old.txt"}, staging("new.txt")); err != nil {
		t.Fatal(err)
	}
	reqs := plan(errors.New("No conversation found"), oneTask)
	check(reqs[0], "s", "new.txt")
	check(reqs[1], "", "new.txt")
	if strings.Contains(reqs[0].Prompt+reqs[1].Prompt, "old.txt") {
		t.Error("removed attachment should not be listed")
	}

	// 失敗すると Runner が会話の ID を消すので、すべて消してやり直すと、添付に触れずに始め直す。
	if err := store.SetSession(it.ID, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateWithFiles(it.ID, "要望", "要望の本文", []string{"new.txt"}, nil); err != nil {
		t.Fatal(err)
	}
	if r := plan(oneTask)[0]; r.Resume != "" || len(r.AddDirs) != 0 || strings.Contains(r.Prompt+r.System, "添付") || !strings.Contains(r.Prompt, "要望の本文") {
		t.Errorf("req = %+v", r)
	}
}

// 修正指示は、会話の続きでも始め直すときでも、対象のタスクと結び付けて渡す。
func TestPlanRevisionsByTask(t *testing.T) {
	in := pipeline.Input{
		Request: docs.Detail{Session: "old", Revisions: []docs.Revision{
			{Task: "gone", Title: "消えたタスク", Text: "前の指示", Applied: true},
			{Task: "c1", Title: "一つ目", Text: "指示1"},
			{Task: "c2", Title: "二つ目", Text: "指示2"},
			{Text: "全体の指示"},
		}},
		Tasks: []docs.Detail{{Item: docs.Item{ID: "c1", Title: "一つ目"}}, {Item: docs.Item{ID: "c2", Title: "二つ目"}}},
	}
	f := &fakeRunner{replies: []any{errors.New("No conversation found"), oneTask}}
	if _, err := (Planner{Runner: f, Workspace: workspace(t)}).Plan(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	const pending = `
# 修正指示

タスク「一つ目」(id: c1)への指示:
<revision>
指示1
</revision>

タスク「二つ目」(id: c2)への指示:
<revision>
指示2
</revision>

要望全体への指示:
<revision>
全体の指示
</revision>
`
	const applied = `
# 反映済みの修正指示

タスク「消えたタスク」(id: gone)への指示:
<revision>
前の指示
</revision>
`
	for i, r := range f.reqs {
		if !strings.Contains(r.Prompt, pending) || strings.Contains(r.Prompt, applied) != (i == 1) {
			t.Errorf("prompt %d:\n%s", i, r.Prompt)
		}
	}
}
