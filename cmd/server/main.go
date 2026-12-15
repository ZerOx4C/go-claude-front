package main

import (
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"

	"go-claude-front/internal/requests"
	"go-claude-front/web"
)

func main() {
	// 待ち受けアドレスは CLAUDE_FRONT_ADDR で変えられる。既定は :8080。
	addr := getEnv("CLAUDE_FRONT_ADDR", ":8080")
	// 要望などの文書は CLAUDE_FRONT_DATA_DIR の下に置く。既定は作業フォルダの data。
	dataDir := getEnv("CLAUDE_FRONT_DATA_DIR", "data")
	// DEV_MODE=1 のときは画面ファイルをディスクから配信し、ビルドし直さずに変更を反映する。
	devMode := os.Getenv("DEV_MODE") == "1"

	var staticFS fs.FS
	if devMode {
		staticFS = os.DirFS("web/static")
	} else {
		var err error
		staticFS, err = web.StaticFS()
		if err != nil {
			log.Fatalf("static files: %v", err)
		}
	}

	reqStore := requests.NewStore(filepath.Join(dataDir, "requests"))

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
		created, err := reqStore.Add(in.Title, in.Body)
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

	log.Printf("listening on %s (dev mode: %v, data dir: %s)", addr, devMode, dataDir)
	if err := http.ListenAndServe(addr, mux); err != nil {
		log.Fatalf("server: %v", err)
	}
}

// getEnv は環境変数の値を返す。未設定または空文字のときは fallback を返す。
func getEnv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Printf("write json: %v", err)
	}
}
