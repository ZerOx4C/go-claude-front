package docs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go-claude-front/internal/slug"
)

func TestAskAndAnswer(t *testing.T) {
	dir := t.TempDir()
	s := NewStore(dir, slug.Dummy{})
	it, err := s.Add(context.Background(), "要望", "本文")
	if err != nil {
		t.Fatal(err)
	}
	s.SetStatus(it.ID, StatusOpen, StatusTasking)

	qs := []Question{
		{Text: "どちら?", Options: []string{"A", "B"}},
		{Text: "どれ?", Multiple: true, Options: []string{"x", "y", "z"}},
	}
	if err := s.AskQuestions(it.ID, StatusWorking, qs); !errors.Is(err, ErrStatusChanged) {
		t.Fatalf("AskQuestions from wrong status err = %v", err)
	}
	if err := s.AskQuestions(it.ID, StatusTasking, qs); err != nil {
		t.Fatal(err)
	}

	// 本文と質問の欄は分かれて読める。
	d, err := s.Get(it.ID)
	if err != nil {
		t.Fatal(err)
	}
	if d.Status != StatusAsking || d.Body != "本文" || len(d.Questions) != 2 || d.Questions[1].Options[2] != "z" {
		t.Fatalf("Get = %+v", d)
	}
	data, _ := os.ReadFile(filepath.Join(dir, it.ID+".md"))
	if !strings.Contains(string(data), "\n本文\n\n"+questionsMarker+"\n## 質問\n") {
		t.Fatalf("file = %s", data)
	}

	bad := []map[int]Answer{
		{0: {}},                             // 選択も自由記述も無い
		{0: {Selected: []string{"A", "B"}}}, // ラジオボタンで2つ
		{0: {Selected: []string{"A"}, Text: "x"}}, // ラジオボタンで選択肢と自由記述
		{1: {Selected: []string{"w"}}},            // 選択肢にない
		{2: {Text: "x"}},                          // 質問が無い
	}
	for _, a := range bad {
		if _, err := s.Answer(it.ID, a); !errors.Is(err, ErrInvalidAnswer) {
			t.Errorf("Answer(%v) err = %v", a, err)
		}
	}

	all, err := s.Answer(it.ID, map[int]Answer{0: {Text: " 補足\r\nです "}})
	if err != nil || all {
		t.Fatalf("Answer first = %v, %v", all, err)
	}
	if _, err := s.Answer(it.ID, map[int]Answer{0: {Text: "やり直し"}}); !errors.Is(err, ErrInvalidAnswer) {
		t.Fatalf("answer again err = %v", err)
	}
	all, err = s.Answer(it.ID, map[int]Answer{1: {Selected: []string{"x", "z"}, Text: "ほか"}})
	if err != nil || !all {
		t.Fatalf("Answer second = %v, %v", all, err)
	}

	// 編集しても質問の欄は残る。
	s.SetStatus(it.ID, StatusAsking, StatusOpen)
	if _, err := s.Update(it.ID, "要望", "新しい本文"); err != nil {
		t.Fatal(err)
	}
	d, _ = s.Get(it.ID)
	if d.Body != "新しい本文" || d.Questions[0].Answer.Text != "補足\nです" || d.Questions[1].Answer.Selected[1] != "z" {
		t.Fatalf("after update = %+v", d)
	}

	s.SetStatus(it.ID, StatusOpen, StatusTasked)
	if _, err := s.Answer(it.ID, map[int]Answer{}); !errors.Is(err, ErrNotAsking) {
		t.Fatalf("Answer not asking err = %v", err)
	}
}
