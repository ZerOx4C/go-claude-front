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
		var in struct {
			Title string `json:"title"`
			Body  string `json:"body"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		created, err := reqStore.Add(r.Context(), in.Title, in.Body)
		if err != nil {
			if errors.Is(err, requests.ErrEmptyTitle) {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			log.Printf("add request: %v", err)
			http.Error(w, "failed to add request", http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusCreated, created)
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
