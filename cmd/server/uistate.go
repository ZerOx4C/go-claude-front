package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sync"

	"go-claude-front/internal/docs"
)

// maxUIState は画面の設定ファイルの大きさの上限。枝の開閉を多く覚えても収まる大きさにする。
const maxUIState = 1 << 20

// uiStateAPI は、画面の表示モードと絞り込みを path のファイルに読み書きする。
// 中身は画面が決める JSON のオブジェクトで、サーバーは形を確かめずにそのまま預かる。
type uiStateAPI struct {
	path string
	mu   sync.Mutex
}

// get は保存した設定を返す。ファイルが無いか壊れていれば、空のオブジェクトを返し、画面は既定値で始める。
func (a *uiStateAPI) get(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	data, err := os.ReadFile(a.path)
	a.mu.Unlock()
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		log.Printf("read ui state: %v", err)
	}
	if err != nil || !isJSONObject(data) {
		data = []byte("{}")
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(data)
}

// put は受け取った設定で置き換える。JSON のオブジェクトでなければ 400 を返す。
func (a *uiStateAPI) put(w http.ResponseWriter, r *http.Request) {
	var raw json.RawMessage
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxUIState)).Decode(&raw); err != nil || !isJSONObject(raw) {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, raw); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	buf.WriteByte('\n')
	a.mu.Lock()
	err := os.MkdirAll(filepath.Dir(a.path), 0o755)
	if err == nil {
		err = docs.WriteFile(a.path, buf.Bytes())
	}
	a.mu.Unlock()
	if err != nil {
		log.Printf("write ui state: %v", err)
		http.Error(w, "保存できませんでした", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// isJSONObject は data が JSON のオブジェクト1つなら true を返す。
func isJSONObject(data []byte) bool {
	var v map[string]json.RawMessage
	return json.Unmarshal(data, &v) == nil && v != nil
}
