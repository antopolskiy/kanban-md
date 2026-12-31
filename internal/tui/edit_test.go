package tui_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/antopolskiy/kanban-md/internal/task"
	"github.com/antopolskiy/kanban-md/internal/tui"
)

func TestEdit_DialogOpensAndCloses(t *testing.T) {
	b, _ := setupTestBoard(t)

	b = sendKey(b, "e")
	v := b.View()
	if !containsStr(v, "Edit task #1") {
		t.Fatalf("expected edit dialog, got:\n%s", v)
	}
	if !containsStr(v, "Step 1/4: Title") {
		t.Fatal("expected title step in edit dialog")
	}
	if !containsStr(v, "enter:save") {
		t.Fatal("expected save hint in edit dialog")
	}

	b = sendSpecialKey(b, tea.KeyEscape)
	if containsStr(b.View(), "Edit task #1") {
		t.Error("expected board view after esc")
	}
}

func TestEdit_StatusBarShowsEditHint(t *testing.T) {
	b, _ := setupTestBoard(t)
	if !containsStr(b.View(), "edit") {
		t.Fatal("expected edit hint in status bar")
	}
}

func TestEdit_PrefillsExistingFields(t *testing.T) {
	b, cfg := setupTestBoard(t)

	path, err := task.FindByID(cfg.TasksPath(), 1)
	if err != nil {
		t.Fatal(err)
	}
	tk, err := task.Read(path)
	if err != nil {
		t.Fatal(err)
	}
	tk.Title = "Editable task"
	tk.Body = "Original body"
	tk.Priority = "critical"
	tk.Tags = []string{"alpha", "beta"}
	if err := task.Write(path, tk); err != nil {
		t.Fatal(err)
	}

	b = sendKey(b, "r")
	b = sendKey(b, "e")
	v := b.View()
	if !containsStr(v, "Editable task") {
		t.Fatal("expected prefilled title")
	}

	b = sendSpecialKey(b, tea.KeyTab)
	v = b.View()
	if !containsStr(v, "Original body") {
		t.Fatal("expected prefilled body")
	}

	b = sendSpecialKey(b, tea.KeyTab)
	v = b.View()
	if !containsStr(v, "> critical") {
		t.Fatalf("expected critical priority selected, got:\n%s", v)
	}

	b = sendSpecialKey(b, tea.KeyTab)
	v = b.View()
	if !containsStr(v, "alpha,beta") {
		t.Fatal("expected prefilled tags")
	}
}

func TestEdit_EnterSavesFromTitleStep(t *testing.T) {
	b, cfg := setupTestBoard(t)

	b = sendKey(b, "e")
	b = typeText(b, " updated")
	_ = sendSpecialKey(b, tea.KeyEnter)

	path, err := task.FindByID(cfg.TasksPath(), 1)
	if err != nil {
		t.Fatal(err)
	}
	tk, err := task.Read(path)
	if err != nil {
		t.Fatal(err)
	}
	if tk.Title != "Task A updated" {
		t.Errorf("title = %q, want %q", tk.Title, "Task A updated")
	}
	if !strings.Contains(filepath.Base(path), "task-a-updated") {
		t.Errorf("expected renamed file slug, got %q", filepath.Base(path))
	}
}

func TestEdit_FullWizardSavesUpdatedFields(t *testing.T) {
	b, cfg := setupTestBoard(t)

	b = sendKey(b, "e")
	for range len("Task A") {
		b = sendSpecialKey(b, tea.KeyBackspace)
	}
	b = typeText(b, "Edited task")

	b = sendSpecialKey(b, tea.KeyTab)
	b = typeText(b, "Updated body")

	b = sendSpecialKey(b, tea.KeyTab)
	b = sendKey(b, "j") // high -> critical

	b = sendSpecialKey(b, tea.KeyTab)
	b = typeText(b, "ui,editing")
	_ = sendSpecialKey(b, tea.KeyEnter)

	path, err := task.FindByID(cfg.TasksPath(), 1)
	if err != nil {
		t.Fatal(err)
	}
	tk, err := task.Read(path)
	if err != nil {
		t.Fatal(err)
	}

	if tk.Title != "Edited task" {
		t.Errorf("title = %q, want %q", tk.Title, "Edited task")
	}
	if tk.Body != "Updated body\n" {
		t.Errorf("body = %q, want %q", tk.Body, "Updated body\\n")
	}
	if tk.Priority != "critical" {
		t.Errorf("priority = %q, want %q", tk.Priority, "critical")
	}
	if len(tk.Tags) != 2 || tk.Tags[0] != "ui" || tk.Tags[1] != "editing" {
		t.Errorf("tags = %v, want [ui editing]", tk.Tags)
	}
}

func TestEdit_FromDetailSavesAndReturnsToDetail(t *testing.T) {
	b, cfg := setupTestBoard(t)

	b = sendSpecialKey(b, tea.KeyEnter)
	if !containsStr(b.View(), "e:edit") {
		t.Fatalf("expected edit hint in details, got:\n%s", b.View())
	}
	b = sendKey(b, "e")
	if !containsStr(b.View(), "Edit task #1") {
		t.Fatalf("expected edit dialog, got:\n%s", b.View())
	}
	b = sendKey(b, "!")
	b = sendSpecialKey(b, tea.KeyEnter)
	if v := b.View(); !containsStr(v, "Task #1: Task A!") {
		t.Fatalf("expected updated details after save, got:\n%s", v)
	}

	path, err := task.FindByID(cfg.TasksPath(), 1)
	if err != nil {
		t.Fatal(err)
	}
	tk, err := task.Read(path)
	if err != nil {
		t.Fatal(err)
	}
	if tk.Title != "Task A!" {
		t.Errorf("title = %q, want %q", tk.Title, "Task A!")
	}

	b = sendSpecialKey(b, tea.KeyEscape)
	if containsStr(b.View(), "Task #1:") {
		t.Error("expected board after leaving details")
	}
}

func TestEdit_FromDetailCancelReturnsToDetail(t *testing.T) {
	b, _ := setupTestBoard(t)

	b = sendSpecialKey(b, tea.KeyEnter)
	b = sendKey(b, "e")
	b = sendKey(b, "!")
	b = sendSpecialKey(b, tea.KeyEscape)
	if v := b.View(); !containsStr(v, "Task #1: Task A") || containsStr(v, "Task A!") {
		t.Fatalf("expected unchanged details after cancel, got:\n%s", v)
	}
}

func TestEdit_FromDetailEditsOpenedRelation(t *testing.T) {
	b := setupParentChildrenBoard(t)

	b = sendSpecialKey(b, tea.KeyEnter)
	parent := strings.SplitN(b.View(), "\n", 2)[0]
	b = sendSpecialKey(b, tea.KeyTab)
	b = sendSpecialKey(b, tea.KeyEnter)
	related := strings.SplitN(b.View(), "\n", 2)[0]
	if related == parent {
		t.Fatalf("expected a related task to open, still at %q", parent)
	}

	b = sendKey(b, "e")
	id := strings.SplitN(strings.TrimPrefix(related, "Task #"), ":", 2)[0]
	if v := b.View(); !containsStr(v, "Edit task #"+id+" ") {
		t.Fatalf("expected edit dialog for #%s, got:\n%s", id, v)
	}
	b = sendSpecialKey(b, tea.KeyEnter)
	if got := strings.SplitN(b.View(), "\n", 2)[0]; got != related {
		t.Fatalf("after save, details = %q, want %q", got, related)
	}
	b = sendSpecialKey(b, tea.KeyEscape)
	if got := strings.SplitN(b.View(), "\n", 2)[0]; got != parent {
		t.Fatalf("after back, details = %q, want %q", got, parent)
	}
}

func TestEdit_FromDetailTaskDeletedMeanwhile(t *testing.T) {
	b, cfg := setupTestBoard(t)

	b = sendSpecialKey(b, tea.KeyEnter)
	b = sendKey(b, "e")
	path, err := task.FindByID(cfg.TasksPath(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	m, _ := b.Update(tui.ReloadMsg{})
	b = sendSpecialKey(m.(*tui.Board), tea.KeyEscape)
	if v := b.View(); containsStr(v, "Task A") || !containsStr(v, "Task B") {
		t.Fatalf("expected board without the deleted task, got:\n%s", v)
	}
}
