package pipeline

import (
	"errors"
	"fmt"
	"slices"

	"go-claude-front/internal/docs"
)

// Related は、アーカイブする文書と一緒にアーカイブする、関係する文書の指定。
type Related struct {
	// Request はタスクの元の要望も含めるか。要望のアーカイブでは使わない。
	Request bool `json:"request"`
	// Tasks は同じ要望のタスクの ID。
	Tasks []string `json:"tasks"`
}

// ArchiveRequest は完了の要望 id をアーカイブする。完了でなければ docs.ErrStatusChanged を返し、何も変えない。
// related で指定したこの要望のタスクのうち、完了のものも一緒にアーカイブする。
func (r *Runner) ArchiveRequest(id string, related Related) error {
	if err := r.requests.SetStatus(id, docs.StatusDone, docs.StatusArchived); err != nil {
		return err
	}
	return r.archiveTasks(id, related.Tasks)
}

// ArchiveTask は完了のタスク id をアーカイブする。完了でなければ docs.ErrStatusChanged を返し、何も変えない。
// related で指定した元の要望と同じ要望のタスクのうち、完了のものも一緒にアーカイブする。
func (r *Runner) ArchiveTask(id string, related Related) error {
	task, err := r.tasks.Get(id)
	if err != nil {
		return err
	}
	if err := r.tasks.SetStatus(id, docs.StatusDone, docs.StatusArchived); err != nil {
		return err
	}
	if task.Request == "" {
		return nil
	}
	if related.Request {
		if err := archiveDone(r.requests, task.Request); err != nil {
			return fmt.Errorf("要望をアーカイブできませんでした: %w", err)
		}
	}
	return r.archiveTasks(task.Request, related.Tasks)
}

// archiveTasks は要望 requestID のタスクのうち、ids にある完了のものをアーカイブする。
func (r *Runner) archiveTasks(requestID string, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	tasks, err := r.tasksOf(requestID)
	if err != nil {
		return err
	}
	for _, t := range tasks {
		if !slices.Contains(ids, t.ID) {
			continue
		}
		if err := archiveDone(r.tasks, t.ID); err != nil {
			return fmt.Errorf("タスクをアーカイブできませんでした: %w", err)
		}
	}
	return nil
}

// archiveDone は文書が完了ならアーカイブする。完了でないものと、無いものはそのままにする。
func archiveDone(s *docs.Store, id string) error {
	err := s.SetStatus(id, docs.StatusDone, docs.StatusArchived)
	if errors.Is(err, docs.ErrStatusChanged) || errors.Is(err, docs.ErrNotFound) {
		return nil
	}
	return err
}
