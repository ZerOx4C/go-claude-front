package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go-claude-front/internal/docs"
	"go-claude-front/internal/pipeline"
)

func TestRevisionAPI(t *testing.T) {
	dir := t.TempDir()
	reqs, tasks := docs.NewStore(filepath.Join(dir, "requests")), docs.NewStore(filepath.Join(dir, "tasks"))
	runner := pipeline.NewRunner(context.Background(), reqs, tasks, pipeline.DummyPlanner{}, pipeline.DummyWorker{})
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/requests/{id}", getHandler(reqs, requestView("")))
	mux.HandleFunc("GET /api/tasks/{id}", getHandler(tasks, taskView(reqs, "")))
	mux.HandleFunc("PUT /api/tasks/{id}/revision", revisionHandler(tasks, taskView(reqs, ""), runner.SaveRevision))
	mux.HandleFunc("POST /api/requests/{id}/revise", startHandler(reqs, requestView(""), runner.ReviseRequest))
	mux.HandleFunc("POST /api/requests/{id}/approve", startHandler(reqs, requestView(""), runner.Approve))
	type detail struct {
		docs.Detail
		Revision string `json:"revision"`
	}
	call := func(method, path, body string, want int) detail {
		t.Helper()
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
		if w.Code != want {
			t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body)
		}
		var d detail
		if want == http.StatusOK {
			if err := json.Unmarshal(w.Body.Bytes(), &d); err != nil {
				t.Fatal(err)
			}
		}
		return d
	}
	wait := func() {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		runner.Wait(ctx)
	}

	req, _ := reqs.Propose("要望", "test-slug", "")
	task, _ := tasks.Propose("タスク", "test-slug", "", docs.Field{Key: "request", Value: req.ID})
	reqPath, taskPath := "/api/requests/"+req.ID, "/api/tasks/"+task.ID

	call("POST", reqPath+"/revise", "{}", http.StatusBadRequest)
	if d := call("PUT", taskPath+"/revision", `{"instruction": "直して"}`, http.StatusOK); d.Revision != "直して" || d.Status != docs.StatusReview {
		t.Errorf("saved = %+v", d)
	}
	// 項目の無い送信では消さない。
	call("PUT", taskPath+"/revision", "{}", http.StatusBadRequest)
	call("PUT", "/api/tasks/missing/revision", `{"instruction": "x"}`, http.StatusNotFound)
	if d := call("GET", taskPath, "", http.StatusOK); d.Revision != "直して" {
		t.Errorf("task = %+v", d)
	}
	if d := call("GET", reqPath, "", http.StatusOK); len(d.Revisions) != 1 || d.Revisions[0] != (docs.Revision{Task: task.ID, Title: "タスク", Text: "直して"}) {
		t.Errorf("request = %+v", d)
	}
	call("POST", reqPath+"/approve", "{}", http.StatusConflict)
	if d := call("PUT", taskPath+"/revision", `{"instruction": " "}`, http.StatusOK); d.Revision != "" {
		t.Errorf("cleared = %+v", d)
	}

	call("PUT", taskPath+"/revision", `{"instruction": "直して"}`, http.StatusOK)
	call("POST", reqPath+"/revise", "{}", http.StatusOK)
	wait()
	if d := call("GET", taskPath, "", http.StatusOK); d.Revision != "" || !strings.Contains(d.Body, "直して") {
		t.Errorf("revised = %+v", d)
	}
	// 要望全体への指示は受け付けない。前の版で反映に失敗して残っているものは、まとめて反映する。
	call("POST", reqPath+"/revise", `{"instruction": "全体"}`, http.StatusBadRequest)
	if err := reqs.SaveRevision(req.ID, "", "", "全体"); err != nil {
		t.Fatal(err)
	}
	call("POST", reqPath+"/revise", "{}", http.StatusOK)
	wait()
	d := call("GET", reqPath, "", http.StatusOK)
	if d.Status != docs.StatusReview || len(d.Revisions) != 2 || d.Revisions[1] != (docs.Revision{Text: "全体", Applied: true}) {
		t.Errorf("request = %+v", d)
	}
	call("POST", reqPath+"/approve", "{}", http.StatusOK)
	call("PUT", taskPath+"/revision", `{"instruction": "x"}`, http.StatusConflict)
}
