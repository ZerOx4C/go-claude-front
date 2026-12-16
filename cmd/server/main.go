package main

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"go-claude-front/internal/claude"
	"go-claude-front/internal/config"
	"go-claude-front/internal/docs"
	"go-claude-front/internal/naming"
	"go-claude-front/internal/pipeline"
	"go-claude-front/internal/tasking"
	"go-claude-front/internal/working"
	"go-claude-front/web"
)

func main() {
	// 設定は作業フォルダの config.yaml から読む。無ければ既定値で動く。
	cfg, err := config.Load(config.DefaultPath)
	if err != nil {
		log.Fatalf("config: %v", err)
	}

	var staticFS fs.FS
	if cfg.DevMode {
		staticFS = os.DirFS("web/static")
	} else {
		staticFS, err = web.StaticFS()
		if err != nil {
			log.Fatalf("static files: %v", err)
		}
	}

	// Claude を使う設定なら、コマンドが無いことに起動した時点で気づけるようにする。
	var namer naming.Namer = naming.FirstLine{}
	var planner pipeline.Planner = pipeline.DummyPlanner{Delay: 5 * time.Second}
	var worker pipeline.Worker = pipeline.DummyWorker{Delay: 5 * time.Second}
	discard := func(docs.Detail) {} // 消したタスクの作業フォルダを片付ける
	reqStore := docs.NewStore(cfg.RequestsDir)
	taskStore := docs.NewStore(cfg.TasksDir)
	if cfg.Claude.Enabled {
		client, err := claude.New(cfg.Claude.Options())
		if err != nil {
			log.Fatal(err)
		}
		namer = naming.Claude{Runner: client, Model: cfg.Claude.Models.Naming, Dir: os.TempDir()}
		planner = tasking.Planner{Runner: client, Model: cfg.Claude.Models.Tasking, Workspace: cfg.WorkspaceDir}

		workClient, err := claude.New(cfg.Claude.WorkOptions())
		if err != nil {
			log.Fatal(err)
		}
		m := cfg.Claude.Models
		w, err := working.New(workClient, taskStore, working.Models{Standard: m.Working, Hard: m.WorkingHard, Verify: m.Verifying}, cfg.WorkspaceDir, cfg.WorktreesDir)
		if err != nil {
			log.Fatal(err)
		}
		worker = w
		discard = func(task docs.Detail) { w.Discard(context.Background(), task) }
	}

	runner := pipeline.NewRunner(context.Background(), reqStore, taskStore, planner, worker)
	if err := runner.Resume(); err != nil {
		log.Fatalf("resume pipeline: %v", err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/requests", listHandler(reqStore))
	mux.HandleFunc("GET /api/requests/{id}", getHandler(reqStore))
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
	mux.HandleFunc("POST /api/requests/{id}/answers", answerHandler(reqStore, runner.AnswerRequest))
	mux.HandleFunc("POST /api/tasks/{id}/answers", answerHandler(taskStore, runner.AnswerTask))
	// 未着手か失敗した要望のタスク化を始める。タスクは、失敗したものの作業をやり直す。
	mux.HandleFunc("POST /api/requests/{id}/start", startHandler(reqStore, runner.StartRequest))
	mux.HandleFunc("POST /api/tasks/{id}/start", startHandler(taskStore, runner.RetryTask))
	// 承認待ちの要望を承認するか、修正指示 {"instruction": "..."} を出す。
	mux.HandleFunc("POST /api/requests/{id}/approve", startHandler(reqStore, runner.Approve))
	mux.HandleFunc("POST /api/requests/{id}/revise", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Instruction string `json:"instruction"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		startHandler(reqStore, func(id string) error { return runner.ReviseRequest(id, in.Instruction) })(w, r)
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
	mux.HandleFunc("GET /api/tasks/{id}", getHandler(taskStore))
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

	log.Printf("listening on %s (dev mode: %v, requests dir: %s, tasks dir: %s)", cfg.Addr, cfg.DevMode, cfg.RequestsDir, cfg.TasksDir)
	if err := http.ListenAndServe(cfg.Addr, mux); err != nil {
		log.Fatalf("server: %v", err)
	}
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

func getHandler(s *docs.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		d, err := s.Get(r.PathValue("id"))
		if err != nil {
			writeStoreError(w, "get", err)
			return
		}
		writeJSON(w, http.StatusOK, d)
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
func answerHandler(s *docs.Store, answer func(string, map[int]docs.Answer) error) http.HandlerFunc {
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
		writeJSON(w, http.StatusOK, d)
	}
}

// startHandler は start で文書を次の状態に進め、進めたあとの文書を返す。
func startHandler(s *docs.Store, start func(string) error) http.HandlerFunc {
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
		writeJSON(w, http.StatusOK, d)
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
