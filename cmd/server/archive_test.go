package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"go-claude-front/internal/docs"
	"go-claude-front/internal/pipeline"
)

func TestArchiveAPI(t *testing.T) {
	dir := t.TempDir()
	reqs, tasks := docs.NewStore(filepath.Join(dir, "requests")), docs.NewStore(filepath.Join(dir, "tasks"))
	runner := pipeline.NewRunner(context.Background(), reqs, tasks, pipeline.DummyPlanner{}, pipeline.DummyWorker{})
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/requests/{id}/archive", archiveHandler(reqs, requestView(""), runner.ArchiveRequest))
	mux.HandleFunc("POST /api/tasks/{id}/archive", archiveHandler(tasks, taskView(reqs, ""), runner.ArchiveTask))
	post := func(path, body string) (int, string) {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("POST", path, strings.NewReader(body)))
		return w.Code, w.Body.String()
	}
	status := func(s *docs.Store, id string) string {
		d, err := s.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		return d.Status
	}

	req, _ := reqs.Add("要望", "test-slug", "")
	task, _ := tasks.Add("タスク", "test-slug", "", docs.Field{Key: "request", Value: req.ID})
	for _, path := range []string{"/api/requests/" + req.ID, "/api/tasks/" + task.ID} {
		if code, body := post(path+"/archive", "{}"); code != http.StatusConflict {
			t.Errorf("open: %d %s", code, body)
		}
	}
	if status(reqs, req.ID) != docs.StatusOpen || status(tasks, task.ID) != docs.StatusOpen {
		t.Fatal("完了でない文書が変わった")
	}

	reqs.SetStatus(req.ID, docs.StatusOpen, docs.StatusDone)
	tasks.SetStatus(task.ID, docs.StatusOpen, docs.StatusDone)
	if code, _ := post("/api/tasks/"+task.ID+"/archive", "x"); code != http.StatusBadRequest {
		t.Errorf("invalid json: %d", code)
	}
	if code, _ := post("/api/tasks/missing/archive", "{}"); code != http.StatusNotFound {
		t.Errorf("missing: %d", code)
	}
	code, body := post("/api/tasks/"+task.ID+"/archive", `{"request": true}`)
	if code != http.StatusOK || !strings.Contains(body, `"status":"archived"`) {
		t.Fatalf("archive: %d %s", code, body)
	}
	if status(reqs, req.ID) != docs.StatusArchived {
		t.Error("元の要望がアーカイブされていない")
	}
	if code, _ := post("/api/requests/"+req.ID+"/archive", "{}"); code != http.StatusConflict {
		t.Errorf("archived: %d", code)
	}
}
