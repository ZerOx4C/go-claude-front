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
	"go-claude-front/internal/pipeline"
	"go-claude-front/internal/slug"
	"go-claude-front/internal/title"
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
	// TODO: まだどの処理も Claude を呼ばない。命名から順に、下の仮の実装と差し替える。
	if cfg.Claude.Enabled {
		if _, err := claude.New(cfg.Claude.Options()); err != nil {
			log.Fatal(err)
		}
		log.Print("claude: 有効ですが、まだどの処理も Claude を呼びません")
	}

	// slug、名前、対象リポジトリ、タスク化、依存関係、作業は、Claude との連携ができるまで仮のものを使う。
	titles := title.Dummy{}
	reqStore := docs.NewStore(cfg.RequestsDir, slug.Dummy{})
	taskStore := docs.NewStore(cfg.TasksDir, slug.Dummy{})
	runner := pipeline.NewRunner(context.Background(), reqStore, taskStore,
		pipeline.DummyRepoSelector{}, pipeline.DummyBreakdowner{Delay: 5 * time.Second}, pipeline.DummyWorker{Delay: 5 * time.Second}, pipeline.DummyPlanner{})
	if err := runner.Resume(); err != nil {
		log.Fatalf("resume pipeline: %v", err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/requests", listHandler(reqStore))
	mux.HandleFunc("GET /api/requests/{id}", getHandler(reqStore))
	mux.HandleFunc("DELETE /api/requests/{id}", deleteHandler(reqStore))
	mux.HandleFunc("POST /api/requests", func(w http.ResponseWriter, r *http.Request) {
		in, ok := decodeInput(w, r, titles)
		if !ok {
			return
		}
		created, err := reqStore.Add(r.Context(), in.Title, in.Body)
		if err != nil {
			writeStoreError(w, "add request", err)
			return
		}
		// 追加した要望はすぐにタスク化を始める。応答はタスク化の終わりを待たない。
		// 始められなくても要望は保存できているので、ログに残して未着手のまま返す。
		if err := runner.StartRequest(created.ID); err != nil {
			log.Printf("start tasking %s: %v", created.ID, err)
		} else {
			created.Status = docs.StatusTasking
		}
		writeJSON(w, http.StatusCreated, created)
	})
	mux.HandleFunc("PUT /api/requests/{id}", func(w http.ResponseWriter, r *http.Request) {
		in, ok := decodeInput(w, r, titles)
		if !ok {
			return
		}
		d, err := reqStore.Update(r.PathValue("id"), in.Title, in.Body)
		if err != nil {
			writeStoreError(w, "update request", err)
			return
		}
		writeJSON(w, http.StatusOK, d)
	})
	// 質問中の要望・タスクへの回答。すべての質問に答えると、タスク化・作業が再開する。
	mux.HandleFunc("POST /api/requests/{id}/answers", answerHandler(reqStore, runner.AnswerRequest))
	mux.HandleFunc("POST /api/tasks/{id}/answers", answerHandler(taskStore, runner.AnswerTask))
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
	// タスクは見るのと、未着手のものを消すのだけ。編集はできない。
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

// runnerState はタスクを始めるかどうかのモード。
type runnerState struct {
	Playing bool `json:"playing"`
}

// input は要望の追加・編集で受け取る JSON。
type input struct {
	Title string `json:"title"`
	Body  string `json:"body"`
}

// decodeInput は要望の JSON を読む。名前が空なら、titles で本文から名前を作る。
// 読めなければ 400 を、名前を作れなければ 500 を返して false を返す。
// 名前も本文も空のときは名前を空のまま返し、Store に ErrEmptyTitle で断らせる。
func decodeInput(w http.ResponseWriter, r *http.Request, titles title.Generator) (input, bool) {
	var in input
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return input{}, false
	}
	if strings.TrimSpace(in.Title) == "" && strings.TrimSpace(in.Body) != "" {
		t, err := titles.Generate(r.Context(), in.Body)
		if err != nil && !errors.Is(err, title.ErrEmpty) {
			log.Printf("generate title: %v", err)
			http.Error(w, "名前を作れませんでした", http.StatusInternalServerError)
			return input{}, false
		}
		in.Title = t
	}
	return in, true
}

// writeStoreError は Store のエラーを HTTP の応答にする。想定外のエラーはログに残して 500 を返す。
func writeStoreError(w http.ResponseWriter, op string, err error) {
	switch {
	case errors.Is(err, docs.ErrEmptyTitle):
		http.Error(w, "名前か内容を入力してください", http.StatusBadRequest)
	case errors.Is(err, docs.ErrNotFound):
		http.Error(w, "見つかりません", http.StatusNotFound)
	case errors.Is(err, docs.ErrInvalidAnswer):
		http.Error(w, err.Error(), http.StatusBadRequest)
	case errors.Is(err, docs.ErrNotAsking), errors.Is(err, docs.ErrStatusChanged):
		http.Error(w, "質問中ではありません", http.StatusConflict)
	case errors.Is(err, docs.ErrNotOpen):
		http.Error(w, "未着手のものだけを編集・削除できます", http.StatusConflict)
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
