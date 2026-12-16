// go-claude-front の本体。画面を専用のウィンドウで開き、閉じられたら終わる。
// -browser を付けるとウィンドウを開かず、ブラウザから使うサーバーとして動く。
package main

import (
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
	"strings"
	"syscall"
	"time"

	"go-claude-front/internal/claude"
	"go-claude-front/internal/config"
	"go-claude-front/internal/docs"
	"go-claude-front/internal/markdown"
	"go-claude-front/internal/naming"
	"go-claude-front/internal/pipeline"
	"go-claude-front/internal/tasking"
	"go-claude-front/internal/window"
	"go-claude-front/internal/working"
	"go-claude-front/web"
)

const appName = "go-claude-front"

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
		if err := run(cfg, serve); err != nil {
			log.Fatal(err)
		}
		return
	}
	// 二重に動かすと同じタスクを2つのプロセスが進めてしまうので、開いているものを手前に出して終わる。
	if window.Raise(appName) {
		return
	}
	if cfgErr != nil {
		fail(cfgErr)
	}
	if err := logToFile(cfg.Data.Log); err != nil {
		log.Printf("log file: %v", err)
	}
	if err := run(cfg, openWindow(cfg.Data.WebView)); err != nil {
		fail(err)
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
	discard := func(docs.Detail) {} // 消したタスクの作業フォルダを片付ける
	reqStore := docs.NewStore(cfg.Data.Requests)
	taskStore := docs.NewStore(cfg.Data.Tasks)
	if cfg.Claude.Enabled {
		client, err := claude.New(cfg.ClaudeOptions())
		if err != nil {
			return err
		}
		namer = naming.Claude{Runner: client, Model: cfg.Claude.Models.Naming, Dir: os.TempDir()}
		planner = tasking.Planner{Runner: client, Model: cfg.Claude.Models.Tasking, Workspace: cfg.WorkspaceDir}

		workClient, err := claude.New(cfg.WorkOptions())
		if err != nil {
			return err
		}
		m := cfg.Claude.Models
		w, err := working.New(workClient, taskStore, working.Models{Standard: m.Working, Hard: m.WorkingHard, Verify: m.Verifying}, cfg.WorkspaceDir, cfg.Data.Worktrees, cfg.Data.Screenshots)
		if err != nil {
			return err
		}
		worker = w
		discard = func(task docs.Detail) { w.Discard(context.Background(), task) }
	}

	// 途中で止まった処理を続ける前に待ち受けを始め、すでに動いているものと同じタスクを進めないようにする。
	ln, err := net.Listen("tcp", cfg.Addr)
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	defer ln.Close()

	work, cancelWork := context.WithCancel(context.Background())
	defer cancelWork()
	runner := pipeline.NewRunner(work, reqStore, taskStore, planner, worker)
	if err := runner.Resume(); err != nil {
		return fmt.Errorf("resume pipeline: %w", err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/requests", listHandler(reqStore))
	mux.HandleFunc("GET /api/requests/{id}", getHandler(reqStore, plainView))
	mux.HandleFunc("DELETE /api/requests/{id}", deleteHandler(reqStore))
	mux.HandleFunc("POST /api/requests", func(w http.ResponseWriter, r *http.Request) {
		body, ok := decodeBody(w, r)
		if !ok {
			return
		}
		// 名前を待つあいだに画面を閉じられても、要望は保存する。
		name, err := namer.Name(context.WithoutCancel(r.Context()), body)
		if err != nil {
			writeStoreError(w, "name request", err)
			return
		}
		created, err := reqStore.Add(name.Title, name.Slug, body)
		if err != nil {
			writeStoreError(w, "add request", err)
			return
		}
		// 追加した要望はすぐにタスク化を始める。応答はタスク化の終わりを待たない。
		// 始められなくても要望は保存できているので、ログに残して未着手のまま返す。要望のページから始め直せる。
		if err := runner.StartRequest(created.ID); err != nil {
			log.Printf("start tasking %s: %v", created.ID, err)
		} else {
			created.Status = docs.StatusTasking
		}
		writeJSON(w, http.StatusCreated, created)
	})
	mux.HandleFunc("PUT /api/requests/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		body, ok := decodeBody(w, r)
		if !ok {
			return
		}
		current, err := reqStore.Get(id)
		if err == nil && !current.Editable() {
			err = docs.ErrNotOpen
		}
		if err != nil {
			writeStoreError(w, "update request", err)
			return
		}
		// 本文が変わっていなければ名前もそのままにし、Claude を呼ばない。ファイル名は編集しても変えないので slug は使わない。
		title := current.Title
		if body != current.Body {
			name, err := namer.Name(context.WithoutCancel(r.Context()), body)
			if err != nil {
				writeStoreError(w, "name request", err)
				return
			}
			title = name.Title
		}
		d, err := reqStore.Update(id, title, body)
		if err != nil {
			writeStoreError(w, "update request", err)
			return
		}
		writeJSON(w, http.StatusOK, d)
	})
	// 質問中の要望・タスクへの回答。すべての質問に答えると、タスク化・作業が再開する。
	mux.HandleFunc("POST /api/requests/{id}/answers", answerHandler(reqStore, plainView, runner.AnswerRequest))
	mux.HandleFunc("POST /api/tasks/{id}/answers", answerHandler(taskStore, taskView, runner.AnswerTask))
	// 未着手か失敗した要望のタスク化を始める。タスクは、失敗したものの作業をやり直す。
	mux.HandleFunc("POST /api/requests/{id}/start", startHandler(reqStore, plainView, runner.StartRequest))
	mux.HandleFunc("POST /api/tasks/{id}/start", startHandler(taskStore, taskView, runner.RetryTask))
	// 承認待ちの要望を承認するか、修正指示 {"instruction": "..."} を出す。
	mux.HandleFunc("POST /api/requests/{id}/approve", startHandler(reqStore, plainView, runner.Approve))
	mux.HandleFunc("POST /api/requests/{id}/revise", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Instruction string `json:"instruction"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		startHandler(reqStore, plainView, func(id string) error { return runner.ReviseRequest(id, in.Instruction) })(w, r)
	})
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
	// タスクは見るのと、承認待ち・未着手・失敗のものを消すのだけ。編集はできない。
	mux.HandleFunc("GET /api/tasks", listHandler(taskStore))
	mux.HandleFunc("GET /api/tasks/{id}", getHandler(taskStore, taskView))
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
		// 残りのタスクがすべて完了していれば、要望を完了にする。
		// 消したタスクに依存していたタスクは、始められるようになる。
		runner.CheckRequestDone(task.Request)
		runner.Schedule()
		w.WriteHeader(http.StatusNoContent)
	})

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

	// 中断した要望とタスクは、次に起動したときに続きから進める。
	cancelWork()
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

// plainView は文書をそのまま返す。
func plainView(d docs.Detail) any { return d }

// taskView はタスクに、本文の Markdown を整形した HTML を添える。整形できなければ添えず、画面は本文を書かれたまま出す。
func taskView(d docs.Detail) any {
	out := struct {
		docs.Detail
		BodyHTML *string `json:"bodyHtml,omitempty"`
	}{Detail: d}
	html, err := markdown.ToHTML(d.Body)
	if err != nil {
		log.Printf("render %s: %v", d.ID, err)
		return out
	}
	out.BodyHTML = &html
	return out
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

func deleteHandler(s *docs.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := s.Delete(r.PathValue("id")); err != nil {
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

// runnerState はタスクを始めるかどうかのモード。
type runnerState struct {
	Playing bool `json:"playing"`
}

// decodeBody は要望の追加・編集の JSON {"body": "本文"} を読み、文書に保存する形(改行は LF、前後の空白なし)の本文を返す。
// 読めなければ 400 を返して false を返す。
func decodeBody(w http.ResponseWriter, r *http.Request) (string, bool) {
	var in struct {
		Body string `json:"body"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return "", false
	}
	return strings.TrimSpace(strings.ReplaceAll(in.Body, "\r\n", "\n")), true
}

// writeStoreError は Store のエラーを HTTP の応答にする。想定外のエラーはログに残して 500 を返す。
func writeStoreError(w http.ResponseWriter, op string, err error) {
	switch {
	case errors.Is(err, naming.ErrEmpty), errors.Is(err, docs.ErrEmptyTitle):
		http.Error(w, "内容を入力してください", http.StatusBadRequest)
	case errors.Is(err, docs.ErrEmptyRevision):
		http.Error(w, "修正指示を入力してください", http.StatusBadRequest)
	case errors.Is(err, pipeline.ErrNoTasks):
		http.Error(w, "タスクが1件もありません", http.StatusConflict)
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
