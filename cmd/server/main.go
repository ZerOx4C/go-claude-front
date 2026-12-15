package main

import (
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"net/http"
	"os"

	"go-claude-front/internal/config"
	"go-claude-front/internal/requests"
	"go-claude-front/internal/slug"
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

	reqStore := requests.NewStore(cfg.RequestsDir, slug.Dummy{}) // slug は Claude との連携ができるまで仮のものを使う

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/requests", func(w http.ResponseWriter, r *http.Request) {
		list, err := reqStore.List()
		if err != nil {
			log.Printf("list requests: %v", err)
			http.Error(w, "failed to list requests", http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusOK, list)
	})
	mux.HandleFunc("POST /api/requests", func(w http.ResponseWriter, r *http.Request) {
		in, ok := decodeRequestInput(w, r)
		if !ok {
			return
		}
		created, err := reqStore.Add(r.Context(), in.Title, in.Body)
		if err != nil {
			writeStoreError(w, "add request", err)
			return
		}
		writeJSON(w, http.StatusCreated, created)
	})
	mux.HandleFunc("GET /api/requests/{id}", func(w http.ResponseWriter, r *http.Request) {
		d, err := reqStore.Get(r.PathValue("id"))
		if err != nil {
			writeStoreError(w, "get request", err)
			return
		}
		writeJSON(w, http.StatusOK, d)
	})
	mux.HandleFunc("PUT /api/requests/{id}", func(w http.ResponseWriter, r *http.Request) {
		in, ok := decodeRequestInput(w, r)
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
	mux.HandleFunc("DELETE /api/requests/{id}", func(w http.ResponseWriter, r *http.Request) {
		if err := reqStore.Delete(r.PathValue("id")); err != nil {
			writeStoreError(w, "delete request", err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	files := http.FileServerFS(staticFS)
	mux.Handle("GET /", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		files.ServeHTTP(w, r)
	}))

	log.Printf("listening on %s (dev mode: %v, requests dir: %s)", cfg.Addr, cfg.DevMode, cfg.RequestsDir)
	if err := http.ListenAndServe(cfg.Addr, mux); err != nil {
		log.Fatalf("server: %v", err)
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

// requestInput は要望の追加・編集で受け取る JSON。
type requestInput struct {
	Title string `json:"title"`
	Body  string `json:"body"`
}

// decodeRequestInput は要望の JSON を読む。読めなければ 400 を返して false を返す。
func decodeRequestInput(w http.ResponseWriter, r *http.Request) (requestInput, bool) {
	var in requestInput
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return requestInput{}, false
	}
	return in, true
}

// writeStoreError は Store のエラーを HTTP の応答にする。想定外のエラーはログに残して 500 を返す。
func writeStoreError(w http.ResponseWriter, op string, err error) {
	switch {
	case errors.Is(err, requests.ErrEmptyTitle):
		http.Error(w, "名前が空です", http.StatusBadRequest)
	case errors.Is(err, requests.ErrNotFound):
		http.Error(w, "要望が見つかりません", http.StatusNotFound)
	case errors.Is(err, requests.ErrNotOpen):
		http.Error(w, "未着手の要望だけを編集・削除できます", http.StatusConflict)
	default:
		log.Printf("%s: %v", op, err)
		http.Error(w, "サーバーでエラーが起きました", http.StatusInternalServerError)
	}
}
