package tui

import (
	"path/filepath"
	"testing"

	"github.com/antopolskiy/kanban-md/internal/board"
	"github.com/antopolskiy/kanban-md/internal/config"
	"github.com/antopolskiy/kanban-md/internal/filelock"
)

// A --sort override applied with SetSortField must not leak into the saved
// config when a task is created, because board.Create saves the whole config.
func TestSetSortFieldNotPersistedWhenTaskCreated(t *testing.T) {
	b, cfg := newWorkflowBoard(t, nil)

	b.SetSortField("title")
	if b.sortField != "title" {
		t.Fatalf("sortField = %q, want title after SetSortField", b.sortField)
	}
	if cfg.TUI.SortField != "" {
		t.Fatalf("SetSortField wrote into the config: tui.sort_field = %q, want unset", cfg.TUI.SortField)
	}

	unlock, err := filelock.Lock(filepath.Join(cfg.Dir(), ".lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer unlock() //nolint:errcheck // best-effort unlock

	if _, createErr := board.Create(b.cfg, board.CreateParams{Title: "New task"}, mouseTestTime); createErr != nil {
		t.Fatal(createErr)
	}

	reloaded, err := config.Load(cfg.Dir())
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.TUI.SortField != "" {
		t.Errorf("saved config has tui.sort_field = %q, want unset", reloaded.TUI.SortField)
	}
}
