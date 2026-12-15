package main

import (
	"io/fs"
	"log"
	"net/http"
	"os"

	"go-claude-front/web"
)

func main() {
	// 待ち受けアドレスは CLAUDE_FRONT_ADDR で変えられる。既定は :8080。
	addr := os.Getenv("CLAUDE_FRONT_ADDR")
	if addr == "" {
		addr = ":8080"
	}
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

	mux := http.NewServeMux()
	files := http.FileServerFS(staticFS)
	mux.Handle("GET /", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		files.ServeHTTP(w, r)
	}))

	log.Printf("listening on %s (dev mode: %v)", addr, devMode)
	if err := http.ListenAndServe(addr, mux); err != nil {
		log.Fatalf("server: %v", err)
	}
}
