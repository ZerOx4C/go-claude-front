// go-claude-front の本体。画面を専用のウィンドウで開き、閉じられたら終わる。
// -browser を付けるとウィンドウを開かず、ブラウザから使うサーバーとして動く。
package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"go-claude-front/internal/claude"
	"go-claude-front/internal/config"
	"go-claude-front/internal/docs"
	"go-claude-front/internal/limits"
	"go-claude-front/internal/lock"
	"go-claude-front/internal/markdown"
	"go-claude-front/internal/naming"
	"go-claude-front/internal/pipeline"
	"go-claude-front/internal/tasking"
	"go-claude-front/internal/window"
	"go-claude-front/internal/working"
	"go-claude-front/web"
)

const appName = "go-claude-front"

// 待ち受けアドレスの既定。ブラウザで開くときは URL が変わらないように固定し、
// ウィンドウで開くときは、ほかのアプリとぶつからないように空いているポートを OS に選ばせる。
const (
	browserAddr = "127.0.0.1:8080"
	windowAddr  = "127.0.0.1:0"
)

func main() {
	browser := flag.Bool("browser", !window.Supported, "ウィンドウを開かず、ブラウザから使う")
	flag.Parse()
	enterConfigDir()
	// 設定は作業フォルダの config.yaml から読む。無ければ既定値で動く。
	cfg, cfgErr := config.Load(config.DefaultPath)
	if cfgErr != nil {
		cfgErr = fmt.Errorf("config: %w", cfgErr)
	}
	if *browser {
		if cfgErr != nil {
			log.Fatal(cfgErr)
		}
		l, _, err := lock.Acquire(cfg.Data.Lock)
		if err != nil {
			log.Fatal(err)
		}
		defer l.Release()
		cfg.Addr = cmp.Or(cfg.Addr, browserAddr)
		if err := run(cfg, serve); err != nil {
			log.Fatal(err)
		}
		return
	}
	if cfgErr != nil {
		fail(cfgErr)
	}
	// 二重に動かすと同じタスクを2つのプロセスが進めてしまうので、開いているものを手前に出して終わる。
	l, err := lockOrRaise(cfg.Data.Lock)
	if err != nil {
		fail(err)
	}
	if l == nil {
		return
	}
	defer l.Release()
	cfg.Addr = cmp.Or(cfg.Addr, windowAddr)
	if err := logToFile(cfg.Data.Log); err != nil {
		log.Printf("log file: %v", err)
	}
	if err := run(cfg, openWindow(cfg.Data.WebView)); err != nil {
		fail(err)
	}
}

// lockOrRaise は path をロックする。ほかのプロセスが持っていれば、そのウィンドウを手前に出して nil を返す。
// 相手が起動の途中か終了の途中でウィンドウが無いことがあるので、しばらくやり直す。
func lockOrRaise(path string) (*lock.Lock, error) {
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		l, holder, err := lock.Acquire(path)
		if !errors.Is(err, lock.ErrHeld) {
			return l, err
		}
		if window.Raise(appName, holder) {
			return nil, nil
		}
		if time.Now().After(deadline) {
			return nil, err
		}
	}
}

// fail はエラーをログとダイアログに出して終わる。
func fail(err error) {
	log.Print(err)
	window.Alert(appName, err.Error())
	os.Exit(1)
}

// enterConfigDir は、作業フォルダに config.yaml が無ければ、実行ファイルのあるフォルダかその上の、
// config.yaml のあるフォルダへ移る。エクスプローラーから bin の中の実行ファイルを開いても、同じ設定で動くようにする。
func enterConfigDir() {
	exe, err := os.Executable()
	if err != nil {
		return
	}
	dir := filepath.Dir(exe)
	for _, d := range []string{".", dir, filepath.Dir(dir)} {
		if _, err := os.Stat(filepath.Join(d, config.DefaultPath)); err == nil {
			if err := os.Chdir(d); err != nil {
				log.Printf("config dir: %v", err)
			}
			return
		}
	}
}

// logToFile はログを path にも追記する。コンソールの無いビルドでは標準エラー出力に書けないので、ファイルを先にする。
func logToFile(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	log.SetOutput(io.MultiWriter(f, os.Stderr))
	return nil
}

// serve は ctx が終わるまで待つ。
func serve(ctx context.Context, _ string, _ *pipeline.Runner) error {
	<-ctx.Done()
	return nil
}

// openWindow は、url をウィンドウで開き、閉じられるか ctx が終わるまで待つ関数を返す。
// WebView2 のキャッシュなどは webView に置く。
func openWindow(webView string) func(context.Context, string, *pipeline.Runner) error {
	return func(ctx context.Context, url string, runner *pipeline.Runner) error {
		data, err := filepath.Abs(webView)
		if err != nil {
			return err
		}
		return window.Run(ctx, window.Options{Title: appName, URL: url, DataPath: data, ConfirmClose: func() string {
			if n := runner.Active(); n > 0 {
				return fmt.Sprintf("処理中の要望・タスクが%d件あります。中断して終了しますか？", n)
			}
			return ""
		}})
	}
}

// run はサーバーを始めて show を呼び、show が戻ったら処理中のものを中断してから戻る。
// Ctrl+C などで終了を求められたら、show に渡す ctx を終わらせる。
func run(cfg config.Config, show func(ctx context.Context, url string, runner *pipeline.Runner) error) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var staticFS fs.FS
	if cfg.DevMode {
		staticFS = os.DirFS("web/static")
	} else {
		var err error
		staticFS, err = web.StaticFS()
		if err != nil {
			return fmt.Errorf("static files: %w", err)
		}
	}

	// Claude を使う設定なら、コマンドが無いことに起動した時点で気づけるようにする。
	var namer naming.Namer = naming.FirstLine{}
	var planner pipeline.Planner = pipeline.DummyPlanner{Delay: 5 * time.Second}
	var worker pipeline.Worker = pipeline.DummyWorker{Delay: 5 * time.Second}
	var login loginer = noLogin{}
	discard := func(docs.Detail) {} // 消したタスクの作業フォルダを片付ける
	reqStore := docs.NewStoreWithAttachments(cfg.Data.Requests, cfg.Data.Attachments)
	taskStore := docs.NewStore(cfg.Data.Tasks)
	if cfg.Claude.Enabled {
		client, err := claude.New(cfg.ClaudeOptions())
		if err != nil {
			return err
		}
		namer = naming.Claude{Runner: client, Model: cfg.Claude.Models.Naming, Dir: os.TempDir()}
		login = claude.NewLogin(client)
		planner = tasking.Planner{Runner: client, Model: cfg.Claude.Models.Tasking, Workspace: cfg.WorkspaceDir}

		workClient, err := claude.New(cfg.WorkOptions())
		if err != nil {
			return err
		}
		m := cfg.Claude.Models
		w, err := working.New(workClient, taskStore, reqStore, working.Models{Standard: m.Working, Hard: m.WorkingHard, Verify: m.Verifying, VerifyHard: m.VerifyingHard}, cfg.WorkspaceDir, cfg.Data.Worktrees, cfg.Data.Screenshots)
		if err != nil {
			return err
		}
		worker = w
		discard = func(task docs.Detail) { w.Discard(context.Background(), task) }
	}

	// 待ち受けられないなら、途中で止まった処理を続ける前に終わる。
	ln, err := net.Listen("tcp", cfg.Addr)
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	defer ln.Close()

	// 消し残しがあっても動作には困らないので、ログに残して続ける。
	if err := reqStore.CleanAttachments(); err != nil {
		log.Printf("clean attachments: %v", err)
	}

	work, cancelWork := context.WithCancel(context.Background())
	defer cancelWork()
	runner := pipeline.NewRunner(work, reqStore, taskStore, planner, worker)
	if err := runner.Resume(); err != nil {
		return fmt.Errorf("resume pipeline: %w", err)
	}

	monitor := limits.New(limits.DefaultCredentials(), limits.DefaultURL, limits.DefaultInterval)
	go monitor.Run(work)

	viewTask := taskView(reqStore, cfg.Data.UsageLog)
	viewRequest := requestView(cfg.Data.UsageLog)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/requests", listHandler(reqStore))
	mux.HandleFunc("GET /api/requests/{id}", getHandler(reqStore, viewRequest))
	// 要望を消すときは、そのタスクも消し、タスクを消したときと同じく作業フォルダを片付ける。
	mux.HandleFunc("DELETE /api/requests/{id}", deleteHandler(func(id string) error { return runner.DeleteRequest(id, discard) }))
	requests := requestAPI{store: reqStore, namer: namer, start: runner.StartRequest, maxUpload: maxUpload}
	mux.HandleFunc("POST /api/requests", requests.add)
	mux.HandleFunc("PUT /api/requests/{id}", requests.update)
	mux.HandleFunc("GET /api/requests/{id}/attachments/{attachment}", requests.attachment)
	// 質問中の要望・タスクへの回答。すべての質問に答えると、タスク化・作業が再開する。
	mux.HandleFunc("POST /api/requests/{id}/answers", answerHandler(reqStore, viewRequest, runner.AnswerRequest))
	mux.HandleFunc("POST /api/tasks/{id}/answers", answerHandler(taskStore, viewTask, runner.AnswerTask))
	// 未着手か失敗した要望のタスク化を始める。タスクは、失敗したものの作業をやり直す。
	mux.HandleFunc("POST /api/requests/{id}/start", startHandler(reqStore, viewRequest, runner.StartRequest))
	mux.HandleFunc("POST /api/tasks/{id}/start", startHandler(taskStore, viewTask, runner.StartTaskManually))
	// 中断したタスクの作業を続きから進める。一時停止モードでも始める。
	mux.HandleFunc("POST /api/tasks/{id}/resume", startHandler(taskStore, viewTask, runner.ResumeTask))
	// 承認待ちの要望を承認するか、配下のタスクに保存した修正指示の反映を始める。
	mux.HandleFunc("POST /api/requests/{id}/approve", startHandler(reqStore, viewRequest, runner.Approve))
	mux.HandleFunc("POST /api/requests/{id}/revise", startHandler(reqStore, viewRequest, runner.ReviseRequest))
	mux.HandleFunc("PUT /api/tasks/{id}/revision", revisionHandler(taskStore, viewTask, runner.SaveRevision))
	// 完了の要望・タスクをアーカイブする。関係する完了の文書も一緒にアーカイブできる。
	mux.HandleFunc("POST /api/requests/{id}/archive", archiveHandler(reqStore, viewRequest, runner.ArchiveRequest))
	mux.HandleFunc("POST /api/tasks/{id}/archive", archiveHandler(taskStore, viewTask, runner.ArchiveTask))
	// タスクを始めるかどうかのモード。{"playing": true} なら再生モード、false なら一時停止モード。
	// 再生モードでは、依存先がすべて完了したタスクから作業を始める。起動したときは一時停止モード。
	mux.HandleFunc("GET /api/runner", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, runnerState{Playing: runner.Playing()})
	})
	mux.HandleFunc("PUT /api/runner", func(w http.ResponseWriter, r *http.Request) {
		var in runnerState
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&in); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		runner.SetPlaying(in.Playing)
		writeJSON(w, http.StatusOK, runnerState{Playing: runner.Playing()})
	})
	// 画面の表示モードと絞り込み。ウィンドウはポートが起動のたびに変わり、ブラウザの保存領域では引き継げないので、データフォルダに置く。
	uiState := &uiStateAPI{path: cfg.Data.UIState}
	mux.HandleFunc("GET /api/ui-state", uiState.get)
	mux.HandleFunc("PUT /api/ui-state", uiState.put)
	// タスクは見るのと、承認待ち・未着手・失敗のものを消すのだけ。編集はできない。
	mux.HandleFunc("GET /api/tasks", listHandler(taskStore))
	mux.HandleFunc("GET /api/tasks/{id}", getHandler(taskStore, viewTask))
	mux.HandleFunc("DELETE /api/tasks/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		task, err := taskStore.Get(id)
		if err == nil {
			err = taskStore.Delete(id)
		}
		if err != nil {
			writeStoreError(w, "delete task", err)
			return
		}
		discard(task)
		runner.DropOrphanRevisions(task.Request)
		// 残りのタスクがすべて完了していれば、要望を完了にする。
		// 消したタスクに依存していたタスクは、始められるようになる。
		runner.CheckRequestDone(task.Request)
		runner.Schedule()
		w.WriteHeader(http.StatusNoContent)
	})

	// Claude の使用量の上限(5時間と週次)の使用割合。
	mux.HandleFunc("GET /api/usage", usageHandler(monitor))

	// Claude Code のログイン。POST はブラウザでのログインを始め、DELETE はそれをやめる。どれも今の状態を返す。
	mux.HandleFunc("GET /api/login", loginHandler(login.Status))
	mux.HandleFunc("POST /api/login", loginHandler(login.Start))
	mux.HandleFunc("DELETE /api/login", loginHandler(func() claude.LoginState {
		login.Cancel()
		return login.Status()
	}))

	files := http.FileServerFS(staticFS)
	mux.Handle("GET /", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		files.ServeHTTP(w, r)
	}))

	url := localURL(ln.Addr())
	log.Printf("listening on %s (dev mode: %v, requests dir: %s, tasks dir: %s)", url, cfg.DevMode, cfg.Data.Requests, cfg.Data.Tasks)
	srv := &http.Server{Handler: mux}
	serveErr := make(chan error, 1)
	go func() {
		serveErr <- srv.Serve(ln)
		stop() // サーバーが止まったら画面も閉じる
	}()
	err = show(ctx, url, runner)
	select {
	case e := <-serveErr:
		err = errors.Join(err, fmt.Errorf("server: %w", e))
	default:
	}

	// 中断した要望は、次に起動したときに続きから進める。タスクは次の起動で中断の状態にする。
	cancelWork()
	login.Close()
	wait, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	runner.Wait(wait)
	// 要望の名前を付けている途中なら、保存し終えるまで待つ。
	if err := srv.Shutdown(wait); err != nil {
		log.Printf("shutdown: %v", err)
	}
	return err
}

// localURL は、addr で待ち受けているサーバーをこの PC から開く URL を返す。
func localURL(addr net.Addr) string {
	host, port, _ := net.SplitHostPort(addr.String())
	if ip := net.ParseIP(host); ip == nil || ip.IsUnspecified() {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port) + "/"
}

func listHandler(s *docs.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		list, err := s.List()
		if err != nil {
			writeStoreError(w, "list", err)
			return
		}
		writeJSON(w, http.StatusOK, list)
	}
}

// view は文書の詳細を、応答の JSON にする値に変える。
type view func(docs.Detail) any

// requestView は要望に、使用量の記録 usageLog から集めた、処理ごとのトークンと費用の合計を添える view を返す。
func requestView(usageLog string) view {
	return func(d docs.Detail) any {
		return struct {
			docs.Detail
			Usage []claude.LabelUsage `json:"usage,omitempty"`
		}{Detail: d, Usage: usageOf(usageLog, d.ID)}
	}
}

// usageOf は文書 id のための Claude の呼び出しで使ったトークンと費用を、処理ごとに合計して返す。
// 記録を読めなければログに残し、無いものとして扱う。
func usageOf(usageLog, id string) []claude.LabelUsage {
	t, err := claude.UsageByLabel(usageLog, id)
	if err != nil {
		log.Printf("usage of %s: %v", id, err)
		return nil
	}
	return t
}

// taskView はタスクに、本文の Markdown を整形した HTML と、reqs の要望に保存した未反映の修正指示と、
// 使用量の記録 usageLog から集めた処理ごとのトークンと費用の合計を添える view を返す。
// 本文を整形できなければ HTML は添えず、画面は本文を書かれたまま出す。
func taskView(reqs *docs.Store, usageLog string) view {
	return func(d docs.Detail) any {
		out := struct {
			docs.Detail
			BodyHTML *string             `json:"bodyHtml,omitempty"`
			Revision string              `json:"revision,omitempty"`
			Usage    []claude.LabelUsage `json:"usage,omitempty"`
		}{Detail: d, Revision: pendingRevision(reqs, d.Item), Usage: usageOf(usageLog, d.ID)}
		html, err := markdown.ToHTML(d.Body)
		if err != nil {
			log.Printf("render %s: %v", d.ID, err)
			return out
		}
		out.BodyHTML = &html
		return out
	}
}

// pendingRevision は承認待ちのタスクへの未反映の修正指示を返す。無ければ空文字を返す。
func pendingRevision(reqs *docs.Store, task docs.Item) string {
	if task.Status != docs.StatusReview {
		return ""
	}
	req, err := reqs.Get(task.Request)
	if err != nil {
		log.Printf("revision of %s: %v", task.ID, err)
		return ""
	}
	for _, r := range req.PendingRevisions() {
		if r.Task == task.ID {
			return r.Text
		}
	}
	return ""
}

func getHandler(s *docs.Store, v view) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		d, err := s.Get(r.PathValue("id"))
		if err != nil {
			writeStoreError(w, "get", err)
			return
		}
		writeJSON(w, http.StatusOK, v(d))
	}
}

// deleteHandler は文書を del で消す。
func deleteHandler(del func(id string) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := del(r.PathValue("id")); err != nil {
			writeStoreError(w, "delete", err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

// answerHandler は回答を受け取って answer に渡し、回答を記録したあとの文書を返す。
// 受け取る JSON は {"answers": {"質問の番号": {"selected": [...], "text": "..."}}}。
func answerHandler(s *docs.Store, v view, answer func(string, map[int]docs.Answer) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Answers map[int]docs.Answer `json:"answers"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		id := r.PathValue("id")
		if err := answer(id, in.Answers); err != nil {
			writeStoreError(w, "answer", err)
			return
		}
		d, err := s.Get(id)
		if err != nil {
			writeStoreError(w, "get", err)
			return
		}
		writeJSON(w, http.StatusOK, v(d))
	}
}

// startHandler は start で文書を次の状態に進め、進めたあとの文書を返す。
func startHandler(s *docs.Store, v view, start func(string) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		err := start(id)
		if errors.Is(err, docs.ErrStatusChanged) {
			http.Error(w, "状態が変わっていたため、実行できませんでした", http.StatusConflict)
			return
		}
		if errors.Is(err, pipeline.ErrDependsNotFinished) {
			http.Error(w, "依存先が完了していないので開始できません", http.StatusConflict)
			return
		}
		if err != nil {
			writeStoreError(w, "start", err)
			return
		}
		d, err := s.Get(id)
		if err != nil {
			writeStoreError(w, "get", err)
			return
		}
		writeJSON(w, http.StatusOK, v(d))
	}
}

// revisionHandler は承認待ちのタスクへの修正指示を save で保存し、保存したあとのタスクを返す。
// 受け取る JSON は {"instruction": "..."}。空白だけなら指示を消す。項目が無いときは、誤って消さないように断る。
func revisionHandler(s *docs.Store, v view, save func(id, text string) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Instruction *string `json:"instruction"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in); err != nil || in.Instruction == nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		startHandler(s, v, func(id string) error { return save(id, *in.Instruction) })(w, r)
	}
}

// archiveHandler は文書を archive でアーカイブし、アーカイブしたあとの文書を返す。
// 受け取る JSON は、一緒にアーカイブする関係する文書を指す {"request": true, "tasks": ["ID"]}。無ければ {}。
func archiveHandler(s *docs.Store, v view, archive func(string, pipeline.Related) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var related pipeline.Related
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&related); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		startHandler(s, v, func(id string) error { return archive(id, related) })(w, r)
	}
}

// usageHandler は、使用量の上限について保持している結果を返す。取得できていない上限には、使用割合の代わりに理由が入る。
func usageHandler(m *limits.Monitor) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, m.Status())
	}
}

// loginer は Claude Code のログインを扱う。本物は claude.Login。
type loginer interface {
	Status() claude.LoginState
	Start() claude.LoginState
	Cancel()
	Close()
}

// noLogin は、Claude を呼ばない仮の実装で使う、ログインの要らない loginer。
type noLogin struct{}

func (noLogin) Status() claude.LoginState { return claude.LoginOK }
func (noLogin) Start() claude.LoginState  { return claude.LoginOK }
func (noLogin) Cancel()                   {}
func (noLogin) Close()                    {}

// loginHandler は do を呼び、そのあとのログインの状態だけを返す。
func loginHandler(do func() claude.LoginState) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]claude.LoginState{"state": do()})
	}
}

// runnerState はタスクを始めるかどうかのモード。
type runnerState struct {
	Playing bool `json:"playing"`
}

// writeStoreError は Store のエラーを HTTP の応答にする。想定外のエラーはログに残して 500 を返す。
func writeStoreError(w http.ResponseWriter, op string, err error) {
	switch {
	case errors.Is(err, naming.ErrEmpty), errors.Is(err, docs.ErrEmptyTitle):
		http.Error(w, "内容を入力してください", http.StatusBadRequest)
	case errors.Is(err, docs.ErrInvalidRepo):
		http.Error(w, "対象リポジトリの名前に、改行や「,」は使えません", http.StatusBadRequest)
	case errors.Is(err, docs.ErrEmptyRevision):
		http.Error(w, "修正指示を入力してください", http.StatusBadRequest)
	case errors.Is(err, docs.ErrPendingRevision):
		http.Error(w, "タスクへの修正指示が残っています。反映するか消してから承認してください", http.StatusConflict)
	case errors.Is(err, pipeline.ErrNoTasks):
		http.Error(w, "タスクが1件もありません", http.StatusConflict)
	case errors.Is(err, docs.ErrAttachmentNotFound):
		http.Error(w, "添付ファイルが見つかりません", http.StatusNotFound)
	case errors.Is(err, docs.ErrNotFound):
		http.Error(w, "見つかりません", http.StatusNotFound)
	case errors.Is(err, docs.ErrInvalidAnswer):
		http.Error(w, err.Error(), http.StatusBadRequest)
	case errors.Is(err, docs.ErrNotAsking), errors.Is(err, docs.ErrStatusChanged):
		http.Error(w, "質問中ではありません", http.StatusConflict)
	case errors.Is(err, docs.ErrNotOpen):
		http.Error(w, "この状態では編集・削除できません", http.StatusConflict)
	default:
		log.Printf("%s: %v", op, err)
		http.Error(w, "サーバーでエラーが起きました", http.StatusInternalServerError)
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Printf("write json: %v", err)
	}
}
