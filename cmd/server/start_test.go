package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"go-claude-front/internal/docs"
	"go-claude-front/internal/pipeline"
)

func TestStartTaskAPI(t *testing.T) {
	dir := t.TempDir()
	reqs, tasks := docs.NewStore(filepath.Join(dir, "requests")), docs.NewStore(filepath.Join(dir, "tasks"))
	runner := pipeline.NewRunner(context.Background(), reqs, tasks, pipeline.DummyPlanner{}, pipeline.DummyWorker{})
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/tasks/{id}/start", startHandler(tasks, taskView(reqs, ""), runner.StartTaskManually))
	post := func(id string) int {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("POST", "/api/tasks/"+id+"/start", nil))
		return w.Code
	}
	first, _ := tasks.Add("先", "test-slug", "")
	second, _ := tasks.Add("後", "test-slug", "")
	if err := tasks.SetDepends(second.ID, []string{first.ID}); err != nil {
		t.Fatal(err)
	}
	if c := post(second.ID); c != http.StatusConflict {
		t.Fatalf("code = %d", c)
	}
	if d, _ := tasks.Get(second.ID); d.Status != docs.StatusOpen {
		t.Fatalf("status = %q", d.Status)
	}
	if c := post(first.ID); c != http.StatusOK {
		t.Fatalf("code = %d", c)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	runner.Wait(ctx)
}
