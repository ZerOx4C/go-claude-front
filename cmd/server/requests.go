package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"mime"
	"net/http"
	"strings"

	"go-claude-front/internal/docs"
	"go-claude-front/internal/naming"
)

const (
	// maxBody は要望の本文(JSON で送るときは送信の全体)の大きさの上限。
	maxBody = 1 << 20
	// maxUpload は添付を含む送信の大きさの上限。
	maxUpload = 200 << 20
)

// requestAPI は要望の追加・編集と、添付の中身を返す API。
type requestAPI struct {
	store *docs.Store
	namer naming.Namer
	// start は要望のタスク化を始める。
	start func(id string) error
	// maxUpload は添付を含む送信の大きさの上限。
	maxUpload int64
}

// requestInput は要望の追加・編集で受け取る内容。
type requestInput struct {
	Body string `json:"body"`
	// Repos は利用者が選んだ対象リポジトリ。編集では記録済みのものをこれに置き換える。
	Repos []string `json:"repos"`
	// Remove は編集で消す添付の ID。追加では使わない。
	Remove []string `json:"remove"`
	// files は受け取った添付。使い終えたら Close する。
	files *docs.Staging
}

func (a requestAPI) add(w http.ResponseWriter, r *http.Request) {
	in, ok := a.decode(w, r)
	defer in.files.Close()
	if !ok {
		return
	}
	// 名前を待つあいだに画面を閉じられても、要望は保存する。
	name, err := a.namer.Name(context.WithoutCancel(r.Context()), in.Body)
	if err != nil {
		writeStoreError(w, "name request", err)
		return
	}
	created, err := a.store.AddWithFiles(name.Title, name.Slug, in.Body, in.files, docs.ReposField(in.Repos...))
	if err != nil {
		writeStoreError(w, "add request", err)
		return
	}
	// 追加した要望は、添付も保存し終えているので、すぐにタスク化を始める。応答はタスク化の終わりを待たない。
	// 始められなくても要望は保存できているので、ログに残して未着手のまま返す。要望のページから始め直せる。
	if err := a.start(created.ID); err != nil {
		log.Printf("start tasking %s: %v", created.ID, err)
	} else {
		created.Status = docs.StatusTasking
	}
	writeJSON(w, http.StatusCreated, created)
}

func (a requestAPI) update(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	in, ok := a.decode(w, r)
	defer in.files.Close()
	if !ok {
		return
	}
	current, err := a.store.Get(id)
	if err == nil && !current.Editable() {
		err = docs.ErrNotOpen
	}
	if err != nil {
		writeStoreError(w, "update request", err)
		return
	}
	// 本文が変わっていなければ名前もそのままにし、Claude を呼ばない。ファイル名は編集しても変えないので slug は使わない。
	title := current.Title
	if in.Body != current.Body {
		name, err := a.namer.Name(context.WithoutCancel(r.Context()), in.Body)
		if err != nil {
			writeStoreError(w, "name request", err)
			return
		}
		title = name.Title
	}
	d, err := a.store.UpdateWithFiles(id, title, in.Body, in.Remove, in.files, docs.ReposField(in.Repos...))
	if err != nil {
		writeStoreError(w, "update request", err)
		return
	}
	writeJSON(w, http.StatusOK, d)
}

// attachment は添付1件の中身を返す。利用者が持ち込んだファイルなので、アプリと同じオリジンでスクリプトとして動かないようにする。
func (a requestAPI) attachment(w http.ResponseWriter, r *http.Request) {
	f, info, err := a.store.OpenAttachment(r.PathValue("id"), r.PathValue("attachment"))
	if err != nil {
		writeStoreError(w, "open attachment", err)
		return
	}
	defer f.Close()
	stat, err := f.Stat()
	if err != nil {
		writeStoreError(w, "open attachment", err)
		return
	}
	disposition := "inline"
	if info.Kind == docs.KindOther {
		disposition = "attachment"
	}
	h := w.Header()
	h.Set("Content-Type", info.ContentType)
	h.Set("Content-Disposition", mime.FormatMediaType(disposition, map[string]string{"filename": info.Name}))
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	h.Set("Cache-Control", "no-store")
	http.ServeContent(w, r, "", stat.ModTime(), f)
}

// decode は要望の追加・編集の内容を読む。本文は文書に保存する形(改行は LF、前後の空白なし)にする。
// 受け取る形は次のどちらか。読めなければエラーを返して false を返す。files はどの場合も nil にしない。
//   - JSON の {"body": "本文", "repos": ["対象リポジトリ"], "remove": ["消す添付の ID"]}
//   - multipart/form-data の body(本文)、repos(対象リポジトリ。何個でも)、remove(消す添付の ID。何個でも)、files(添付。何個でも)
func (a requestAPI) decode(w http.ResponseWriter, r *http.Request) (requestInput, bool) {
	in := requestInput{files: a.store.NewStaging()}
	if t, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); t == "multipart/form-data" {
		if err := a.readForm(r, &in); err != nil {
			a.writeFormError(w, r, err)
			return in, false
		}
	} else if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(&in); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return in, false
	}
	in.Body = strings.TrimSpace(strings.ReplaceAll(in.Body, "\r\n", "\n"))
	repos, err := docs.CleanRepos(in.Repos)
	if err != nil {
		writeStoreError(w, "read request", err)
		return in, false
	}
	in.Repos = repos
	return in, true
}

// errFieldTooLarge は本文などの欄が maxBody を超えたときのエラー。
var errFieldTooLarge = errors.New("form field is too large")

// readForm は multipart/form-data を in に読む。ParseMultipartForm には件数の上限があるので、1つずつ読む。
func (a requestAPI) readForm(r *http.Request, in *requestInput) error {
	if r.ContentLength > a.maxUpload {
		return &http.MaxBytesError{Limit: a.maxUpload}
	}
	original := r.Body
	// w を渡すと上限を超えたときに接続が切られ、writeFormError で残りを読み捨てられない。
	r.Body = http.MaxBytesReader(nil, original, a.maxUpload)
	defer func() { r.Body = original }()
	form, err := r.MultipartReader()
	if err != nil {
		return err
	}
	for {
		part, err := form.NextPart()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		switch part.FormName() {
		case "files":
			if err := in.files.Save(part.FileName(), part); err != nil {
				return err
			}
		case "body", "repos", "remove":
			value, err := io.ReadAll(io.LimitReader(part, maxBody+1))
			if err != nil {
				return err
			}
			if len(value) > maxBody {
				return errFieldTooLarge
			}
			switch part.FormName() {
			case "body":
				in.Body = string(value)
			case "repos":
				in.Repos = append(in.Repos, string(value))
			default:
				in.Remove = append(in.Remove, string(value))
			}
		}
	}
}

// writeFormError は readForm のエラーを応答にする。
func (a requestAPI) writeFormError(w http.ResponseWriter, r *http.Request, err error) {
	var tooLarge *http.MaxBytesError
	var file *fs.PathError
	switch {
	case errors.As(err, &tooLarge):
		a.drain(r)
		http.Error(w, fmt.Sprintf("添付ファイルが大きすぎます。1回に送れるのは、合わせて%dMBまでです", a.maxUpload>>20), http.StatusRequestEntityTooLarge)
	case errors.Is(err, errFieldTooLarge):
		a.drain(r)
		http.Error(w, fmt.Sprintf("本文が長すぎます。%dMBまでにしてください", maxBody>>20), http.StatusRequestEntityTooLarge)
	case errors.As(err, &file):
		writeStoreError(w, "save attachment", err)
	default:
		http.Error(w, "invalid form", http.StatusBadRequest)
	}
}

// drain は送信の残りを読み捨てる。読まずに応答すると、送っている途中のブラウザでは接続のエラーになり、
// 理由が利用者に伝わらない。際限なく読まないよう、上限の10倍であきらめる。
func (a requestAPI) drain(r *http.Request) {
	io.CopyN(io.Discard, r.Body, a.maxUpload*10)
}
