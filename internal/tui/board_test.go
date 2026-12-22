package tui_test

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/antopolskiy/kanban-md/internal/config"
	"github.com/antopolskiy/kanban-md/internal/date"
	"github.com/antopolskiy/kanban-md/internal/task"
	"github.com/antopolskiy/kanban-md/internal/tui"
)

const (
	statusTodo       = "todo"
	priorityCritical = "critical"
	viewLoading      = "Loading..."
)

// testRefTime is a fixed reference time used for task Updated timestamps in tests.
var testRefTime = time.Date(2026, 1, 15, 10, 0, 0, 0, time.UTC) //nolint:gochecknoglobals // test helper

// testNow returns a fixed time 2 hours after testRefTime, so all test tasks show "2h" age.
func testNow() time.Time { return testRefTime.Add(2 * time.Hour) }

// setupTestBoard creates a temp kanban directory with a config and tasks,
// then returns a Board model ready for testing.
func setupTestBoard(t *testing.T) (*tui.Board, *config.Config) {
	t.Helper()

	dir := t.TempDir()
	kanbanDir := filepath.Join(dir, "kanban")
	tasksDir := filepath.Join(kanbanDir, "tasks")

	if err := os.MkdirAll(tasksDir, 0o750); err != nil {
		t.Fatalf("creating dirs: %v", err)
	}

	cfg := config.NewDefault("Test Board")
	cfg.SetDir(kanbanDir)
	if err := cfg.Save(); err != nil {
		t.Fatalf("saving config: %v", err)
	}

	// Create test tasks.
	tasks := []struct {
		id       int
		title    string
		status   string
		priority string
	}{
		{1, "Task A", "backlog", "high"},
		{2, "Task B", "backlog", "medium"},
		{3, "Task C", "in-progress", "high"},
		{4, "Task D", "done", "low"},
	}

	for _, tt := range tasks {
		tk := &task.Task{
			ID:       tt.id,
			Title:    tt.title,
			Status:   tt.status,
			Priority: tt.priority,
			Updated:  testRefTime,
		}
		path := filepath.Join(tasksDir, task.GenerateFilename(tt.id, tt.title))
		if err := task.Write(path, tk); err != nil {
			t.Fatalf("writing task: %v", err)
		}
	}

	b := tui.NewBoard(cfg)
	b.SetNow(testNow)
	// Simulate window size.
	b.Update(tea.WindowSizeMsg{Width: 120, Height: 40})

	return b, cfg
}

func sendKey(b *tui.Board, k string) *tui.Board {
	m, _ := b.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)})
	return m.(*tui.Board)
}

func sendSpecialKey(b *tui.Board, k tea.KeyType) *tui.Board {
	m, _ := b.Update(tea.KeyMsg{Type: k})
	return m.(*tui.Board)
}

func TestBoard_NarrowTerminalNoPanic(t *testing.T) {
	dir := t.TempDir()
	kanbanDir := filepath.Join(dir, "kanban")
	tasksDir := filepath.Join(kanbanDir, "tasks")
	if err := os.MkdirAll(tasksDir, 0o750); err != nil {
		t.Fatal(err)
	}

	cfg := config.NewDefault("Narrow Test")
	cfg.SetDir(kanbanDir)
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}

	// Create a task with tags to exercise tag truncation at narrow widths.
	tk := &task.Task{
		ID:       1,
		Title:    "Task with tags",
		Status:   "backlog",
		Priority: "high",
		Tags:     []string{"backend", "api", "urgent"},
		Updated:  testRefTime,
	}
	path := filepath.Join(tasksDir, task.GenerateFilename(1, "task-with-tags"))
	if err := task.Write(path, tk); err != nil {
		t.Fatal(err)
	}

	b := tui.NewBoard(cfg)
	b.SetNow(testNow)

	// Test progressively narrower widths — none should panic.
	for _, w := range []int{80, 60, 40, 20, 10, 4, 1} {
		t.Run(fmt.Sprintf("width_%d", w), func(t *testing.T) {
			b.Update(tea.WindowSizeMsg{Width: w, Height: 20})
			v := b.View()
			if v == "" {
				t.Error("expected non-empty view")
			}
		})
	}
}

func TestBoard_InitialState(t *testing.T) {
	b, _ := setupTestBoard(t)
	v := b.View()

	// Should show all status columns.
	if v == "" || v == viewLoading {
		t.Error("expected board view, got empty or loading")
	}

	// Board should contain task titles.
	if !containsStr(v, "Task A") {
		t.Error("expected Task A in view")
	}
	if !containsStr(v, "Task C") {
		t.Error("expected Task C in view")
	}
}

func TestBoard_NavigateColumns(t *testing.T) {
	b, _ := setupTestBoard(t)

	// Move right twice, then left twice — should not panic.
	b = sendKey(b, "l")
	b = sendKey(b, "l")
	b = sendKey(b, "h")
	b = sendKey(b, "h")

	// Moving left past column 0 should not panic.
	b = sendKey(b, "h")

	// View should render without issues.
	v := b.View()
	if v == "" || v == viewLoading {
		t.Error("expected valid board view after navigation")
	}
}

func TestBoard_NavigateRows(t *testing.T) {
	b, _ := setupTestBoard(t)

	// Column 0 (backlog) has 2 tasks. Move down.
	b = sendKey(b, "j")

	// Move down again should not crash (already at last).
	b = sendKey(b, "j")

	// Move up back.
	b = sendKey(b, "k")

	// Should not panic.
	_ = b.View()
}

func TestBoard_EnterDetail(t *testing.T) {
	b, _ := setupTestBoard(t)

	// Press enter to see detail.
	b = sendKey(b, "enter")
	v := b.View()

	// Detail view should show task fields.
	if !containsStr(v, "Status:") {
		t.Error("expected detail view with Status field")
	}

	// Press esc to go back.
	b = sendSpecialKey(b, tea.KeyEsc)
	v = b.View()

	// Should be back to board.
	if containsStr(v, "Press q/esc to go back") {
		t.Error("expected to return to board view")
	}
}

func TestBoard_MoveDialog(t *testing.T) {
	b, _ := setupTestBoard(t)

	// Press m to open move dialog.
	b = sendKey(b, "m")
	v := b.View()

	if !containsStr(v, "Move #") {
		t.Error("expected move dialog")
	}
	if !containsStr(v, "(current)") {
		t.Error("expected current status marker in move dialog")
	}

	// Press esc to cancel.
	b = sendSpecialKey(b, tea.KeyEsc)
	_ = b.View()
}

func TestBoard_MoveTask(t *testing.T) {
	b, cfg := setupTestBoard(t)

	// Select task in backlog, move to todo.
	b = sendKey(b, "m")

	// Move cursor down to "todo".
	b = sendKey(b, "j")

	// Press enter to confirm.
	_ = sendKey(b, "enter")

	// Verify the task was actually moved.
	path, err := task.FindByID(cfg.TasksPath(), 1)
	if err != nil {
		t.Fatalf("finding task: %v", err)
	}
	tk, err := task.Read(path)
	if err != nil {
		t.Fatalf("reading task: %v", err)
	}
	if tk.Status != statusTodo {
		t.Errorf("expected status 'todo', got %q", tk.Status)
	}
}

func TestBoard_MoveNext(t *testing.T) {
	b, cfg := setupTestBoard(t)

	// Press N to move to next status.
	b = sendKey(b, "n")

	// Task 1 was in backlog, should now be in todo.
	path, err := task.FindByID(cfg.TasksPath(), 1)
	if err != nil {
		t.Fatalf("finding task: %v", err)
	}
	tk, err := task.Read(path)
	if err != nil {
		t.Fatalf("reading task: %v", err)
	}
	if tk.Status != statusTodo {
		t.Errorf("expected status 'todo', got %q", tk.Status)
	}

	_ = b.View()
}

func TestBoard_MovePrev(t *testing.T) {
	b, cfg := setupTestBoard(t)

	// Navigate to the in-progress column (index 2) which has Task C.
	b = sendKey(b, "l") // → todo
	b = sendKey(b, "l") // → in-progress

	// Press P to move to previous status.
	b = sendKey(b, "p")

	// Task 3 was in in-progress, should now be in todo.
	path, err := task.FindByID(cfg.TasksPath(), 3)
	if err != nil {
		t.Fatalf("finding task: %v", err)
	}
	tk, err := task.Read(path)
	if err != nil {
		t.Fatalf("reading task: %v", err)
	}
	if tk.Status != statusTodo {
		t.Errorf("expected status 'todo', got %q", tk.Status)
	}

	_ = b.View()
}

func TestBoard_MoveToRequireClaimStatus(t *testing.T) {
	b, cfg := setupTestBoard(t)

	// Default config has require_claim: true for in-progress.
	// Move task 1 from backlog → todo using N.
	b = sendKey(b, "n") // backlog → todo

	// After moveNext + loadTasks, cursor stays at backlog column.
	// Navigate to the todo column where task 1 now lives.
	b = sendKey(b, "l") // → todo column

	// Now move task 1 from todo → in-progress.
	b = sendKey(b, "n") // todo → in-progress

	// Verify the task reached in-progress (not blocked by require_claim).
	path, err := task.FindByID(cfg.TasksPath(), 1)
	if err != nil {
		t.Fatalf("finding task: %v", err)
	}
	tk, err := task.Read(path)
	if err != nil {
		t.Fatalf("reading task: %v", err)
	}
	if tk.Status != "in-progress" {
		t.Errorf("expected status 'in-progress', got %q", tk.Status)
	}

	// Check view has no error.
	v := b.View()
	if containsStr(v, "require") || containsStr(v, "claim") {
		t.Errorf("expected no claim error in view, got:\n%s", v)
	}
}

func TestBoard_MovePrevAtFirst(t *testing.T) {
	b, _ := setupTestBoard(t)

	// Task 1 is in backlog (first status). P should show an error.
	b = sendKey(b, "p")
	v := b.View()

	if !containsStr(v, "already at the first status") {
		t.Error("expected error message when trying to move past first status")
	}
}

func TestBoard_DeleteTask(t *testing.T) {
	b, cfg := setupTestBoard(t)

	// Press d to start delete.
	b = sendKey(b, "d")
	v := b.View()

	if !containsStr(v, "Delete task?") {
		t.Error("expected delete confirmation dialog")
	}

	// Press y to confirm.
	b = sendKey(b, "y")

	// Task 1 should be archived (soft delete) and remain on disk.
	path, err := task.FindByID(cfg.TasksPath(), 1)
	if err != nil {
		t.Fatalf("expected task 1 file to remain, got error: %v", err)
	}
	tk, err := task.Read(path)
	if err != nil {
		t.Fatalf("reading task 1 after delete: %v", err)
	}
	if tk.Status != statusArchived {
		t.Errorf("status = %q, want %s", tk.Status, statusArchived)
	}

	_ = b.View()
}

func TestBoard_DeleteCancel(t *testing.T) {
	b, cfg := setupTestBoard(t)

	b = sendKey(b, "d")
	b = sendKey(b, "n")

	// Task should still exist.
	_, err := task.FindByID(cfg.TasksPath(), 1)
	if err != nil {
		t.Error("expected task 1 to still exist after cancel")
	}

	_ = b.View()
}

func TestBoard_EscQuitFromBoard(t *testing.T) {
	b, _ := setupTestBoard(t)

	// Pressing Esc on the board view should produce a quit command.
	_, cmd := b.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if cmd == nil {
		t.Fatal("expected quit command from Esc on board view, got nil")
	}
	// Execute the cmd to verify it produces a QuitMsg.
	msg := cmd()
	if _, ok := msg.(tea.QuitMsg); !ok {
		t.Errorf("expected tea.QuitMsg, got %T", msg)
	}
}

func TestBoard_HelpShowsEscAsQuit(t *testing.T) {
	b, _ := setupTestBoard(t)

	b = sendKey(b, "?")
	v := b.View()

	if !containsStr(v, "esc") {
		t.Error("expected help view to mention esc as a quit key")
	}
}

func TestBoard_ExternalEditorShortcut(t *testing.T) {
	t.Setenv("VISUAL", "hx")
	t.Setenv("EDITOR", "vim")
	b, _ := setupTestBoard(t)

	m, cmd := b.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("E")})
	if cmd == nil {
		t.Fatal("expected E to return an external editor command")
	}
	if containsStr(m.(*tui.Board).View(), "Edit task #1") {
		t.Fatal("expected E to keep the built-in edit dialog closed")
	}
}

func TestBoard_ExternalEditorShortcutRequiresEditor(t *testing.T) {
	t.Setenv("VISUAL", "")
	t.Setenv("EDITOR", "")
	t.Setenv("PATH", t.TempDir())
	b, _ := setupTestBoard(t)

	m, cmd := b.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("E")})
	if cmd != nil {
		t.Fatal("expected no command when VISUAL and EDITOR are unset")
	}
	if !containsStr(m.(*tui.Board).View(), "$VISUAL or $EDITOR") {
		t.Fatal("expected missing editor error in the board view")
	}
}

func TestBoard_ExternalEditorErrorClearsOnNextKeyAction(t *testing.T) {
	t.Setenv("VISUAL", "")
	t.Setenv("EDITOR", "")
	t.Setenv("PATH", t.TempDir())
	b, _ := setupTestBoard(t)

	b = sendKey(b, "E")
	if !containsStr(b.View(), "$VISUAL or $EDITOR") {
		t.Fatal("expected missing editor error before the next action")
	}

	b = sendKey(b, "j")
	if containsStr(b.View(), "$VISUAL or $EDITOR") {
		t.Fatal("expected the next key action to clear the editor error")
	}
}

func TestBoard_ExternalEditorErrorClearsOnNextMouseAction(t *testing.T) {
	t.Setenv("VISUAL", "")
	t.Setenv("EDITOR", "")
	t.Setenv("PATH", t.TempDir())
	b, _ := setupTestBoard(t)
	b.SetMouseEnabled(true)

	b = sendKey(b, "E")
	if !containsStr(b.View(), "$VISUAL or $EDITOR") {
		t.Fatal("expected missing editor error before the next action")
	}

	m, _ := b.Update(tea.MouseMsg{X: 0, Y: 0, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	b = m.(*tui.Board)
	if containsStr(b.View(), "$VISUAL or $EDITOR") {
		t.Fatal("expected the next mouse action to clear the editor error")
	}
}

func TestBoard_HelpShowsExternalEditorShortcut(t *testing.T) {
	b, _ := setupTestBoard(t)

	b = sendKey(b, "?")
	if !containsStr(b.View(), "Open selected task in $VISUAL, $EDITOR, or vi") {
		t.Fatal("expected help view to describe the external editor shortcut")
	}
}

func TestBoard_StatusBarShowsQuit(t *testing.T) {
	b, _ := setupTestBoard(t)

	v := b.View()

	if !containsStr(v, "quit") {
		t.Error("expected status bar to mention quit")
	}
}

func TestBoard_StatusBarShowsPriorityHint(t *testing.T) {
	b, _ := setupTestBoard(t)

	v := b.View()

	if !containsStr(v, "+/- priority") {
		t.Error("expected status bar to contain +/- priority hint")
	}
}

func TestBoard_HelpView(t *testing.T) {
	b, _ := setupTestBoard(t)

	b = sendKey(b, "?")
	v := b.View()

	if !containsStr(v, "Keyboard Shortcuts") {
		t.Error("expected help view")
	}

	// Any key should close help.
	b = sendKey(b, "q")
	v = b.View()

	if containsStr(v, "Keyboard Shortcuts") {
		t.Error("expected help view to close")
	}
}

func TestBoard_Refresh(t *testing.T) {
	b, cfg := setupTestBoard(t)

	// Create a new task externally.
	tk := &task.Task{
		ID:       5,
		Title:    "External Task",
		Status:   "todo",
		Priority: "medium",
	}
	path := filepath.Join(cfg.TasksPath(), task.GenerateFilename(5, "External Task"))
	if err := task.Write(path, tk); err != nil {
		t.Fatalf("writing task: %v", err)
	}

	// Press r to refresh.
	b = sendKey(b, "r")
	v := b.View()

	if !containsStr(v, "External Task") {
		t.Error("expected External Task in view after refresh")
	}
}

func TestBoard_EmptyBoard(t *testing.T) {
	dir := t.TempDir()
	kanbanDir := filepath.Join(dir, "kanban")
	tasksDir := filepath.Join(kanbanDir, "tasks")

	if err := os.MkdirAll(tasksDir, 0o750); err != nil {
		t.Fatalf("creating dirs: %v", err)
	}

	cfg := config.NewDefault("Empty Board")
	cfg.SetDir(kanbanDir)
	if err := cfg.Save(); err != nil {
		t.Fatalf("saving config: %v", err)
	}

	b := tui.NewBoard(cfg)
	b.Update(tea.WindowSizeMsg{Width: 120, Height: 40})

	v := b.View()
	if !containsStr(v, "(empty)") {
		t.Error("expected empty column indicator")
	}
}

func TestBoard_HideEmptyColumns_ConfigEnabled(t *testing.T) {
	_, cfg := setupTestBoard(t)
	cfg.TUI.HideEmptyColumns = true

	b := tui.NewBoard(cfg)
	b.SetNow(testNow)
	b.Update(tea.WindowSizeMsg{Width: 120, Height: 40})

	v := b.View()
	if containsStr(v, "todo (0)") {
		t.Error("expected todo empty column to be hidden")
	}
	if containsStr(v, "review (0)") {
		t.Error("expected review empty column to be hidden")
	}
	if !containsStr(v, "backlog (2)") {
		t.Error("expected non-empty backlog column to remain visible")
	}
}

func TestBoard_HideEmptyColumns_AllEmptyFallback(t *testing.T) {
	dir := t.TempDir()
	kanbanDir := filepath.Join(dir, "kanban")
	tasksDir := filepath.Join(kanbanDir, "tasks")

	if err := os.MkdirAll(tasksDir, 0o750); err != nil {
		t.Fatalf("creating dirs: %v", err)
	}

	cfg := config.NewDefault("Empty Board")
	cfg.TUI.HideEmptyColumns = true
	cfg.SetDir(kanbanDir)
	if err := cfg.Save(); err != nil {
		t.Fatalf("saving config: %v", err)
	}

	b := tui.NewBoard(cfg)
	b.Update(tea.WindowSizeMsg{Width: 120, Height: 40})

	v := b.View()
	if containsStr(v, "No statuses configured.") {
		t.Error("expected fallback columns on empty board, got no-statuses message")
	}
	if !containsStr(v, "(empty)") {
		t.Error("expected empty column indicator even with hide_empty_columns enabled")
	}
}

func TestBoard_ClaimedByDisplayed(t *testing.T) {
	dir := t.TempDir()
	kanbanDir := filepath.Join(dir, "kanban")
	tasksDir := filepath.Join(kanbanDir, "tasks")

	if err := os.MkdirAll(tasksDir, 0o750); err != nil {
		t.Fatalf("creating dirs: %v", err)
	}

	cfg := config.NewDefault("Test Board")
	cfg.SetDir(kanbanDir)
	if err := cfg.Save(); err != nil {
		t.Fatalf("saving config: %v", err)
	}

	// Create a task with ClaimedBy set.
	tk := &task.Task{
		ID:        1,
		Title:     "Claimed task",
		Status:    "in-progress",
		Priority:  "high",
		ClaimedBy: "agent-1",
	}
	path := filepath.Join(tasksDir, task.GenerateFilename(1, "Claimed task"))
	if err := task.Write(path, tk); err != nil {
		t.Fatalf("writing task: %v", err)
	}

	b := tui.NewBoard(cfg)
	b.Update(tea.WindowSizeMsg{Width: 120, Height: 40})

	v := b.View()
	if !containsStr(v, "@agent-1") {
		t.Error("expected @agent-1 in board view for claimed task")
	}

	// Also check detail view.
	b = sendSpecialKey(b, tea.KeyEnter)
	v = b.View()
	if !containsStr(v, "agent-1") {
		t.Error("expected agent-1 in detail view for claimed task")
	}
}

// ansiRe matches ANSI escape sequences (SGR and other CSI sequences).
var ansiRe = regexp.MustCompile(`\x1b\[[0-9;]*[a-zA-Z]`)

func stripANSI(s string) string { return ansiRe.ReplaceAllString(s, "") }

func containsStr(haystack, needle string) bool {
	// Strip ANSI codes so glamour-rendered body text is searchable.
	haystack = stripANSI(haystack)
	return strings.Contains(haystack, needle)
}

func findSubstring(s, sub string) bool {
	s = stripANSI(s)
	return strings.Contains(s, sub)
}

// indexOfStr returns the byte index of sub in s after stripping ANSI codes,
// or -1 if not present.
func indexOfStr(s, sub string) int {
	return strings.Index(stripANSI(s), sub)
}

// addLongBodyToTask modifies a task file to have a multi-line body.
func addLongBodyToTask(t *testing.T, cfg *config.Config, taskID, lineCount int) { //nolint:unparam // helper accepts any task ID
	t.Helper()
	path, err := task.FindByID(cfg.TasksPath(), taskID)
	if err != nil {
		t.Fatalf("finding task %d: %v", taskID, err)
	}
	tk, err := task.Read(path)
	if err != nil {
		t.Fatalf("reading task %d: %v", taskID, err)
	}
	var bodyLines []string
	for i := 1; i <= lineCount; i++ {
		bodyLines = append(bodyLines, fmt.Sprintf("Body line %d content here", i))
	}
	tk.Body = strings.Join(bodyLines, "\n")
	if err := task.Write(path, tk); err != nil {
		t.Fatalf("writing task %d: %v", taskID, err)
	}
}

// --- Bug #55: Detail view starts at bottom, scrolling doesn't work ---

func TestBoard_DetailStartsAtTop(t *testing.T) {
	b, cfg := setupTestBoard(t)
	addLongBodyToTask(t, cfg, 1, 50)

	b = sendKey(b, "r")     // refresh to pick up body change
	b = sendKey(b, "enter") // enter detail view
	v := b.View()

	// Should show title at the top.
	if !containsStr(v, "Task #1") {
		t.Error("expected Task #1 in detail view")
	}
	// First body line should be visible.
	if !containsStr(v, "Body line 1") {
		t.Error("expected first body line visible")
	}
}

func TestBoard_DetailFitsTerminal(t *testing.T) {
	b, cfg := setupTestBoard(t)
	addLongBodyToTask(t, cfg, 1, 50) // 50 body lines + metadata > 40 lines

	b = sendKey(b, "r")
	b = sendKey(b, "enter")
	v := b.View()

	lines := strings.Split(v, "\n")
	if len(lines) > 40 {
		t.Errorf("detail view has %d lines, exceeds terminal height 40", len(lines))
	}
}

func TestBoard_DetailScrollDown(t *testing.T) {
	b, cfg := setupTestBoard(t)
	addLongBodyToTask(t, cfg, 1, 50)

	b = sendKey(b, "r")
	b = sendKey(b, "enter")

	// Scroll down 20 lines.
	for range 20 {
		b = sendKey(b, "j")
	}
	v := b.View()

	// After scrolling, the first body line should be gone.
	if containsStr(v, "Body line 1 content") {
		t.Error("expected first body line to be scrolled out of view")
	}
}

// --- Bug #56: Detail view doesn't wrap long lines ---

func TestBoard_DetailWrapsLongLines(t *testing.T) {
	b, cfg := setupTestBoard(t)

	path, err := task.FindByID(cfg.TasksPath(), 1)
	if err != nil {
		t.Fatalf("finding task: %v", err)
	}
	tk, err := task.Read(path)
	if err != nil {
		t.Fatalf("reading task: %v", err)
	}
	tk.Body = strings.Repeat("word ", 50) // 250 chars, exceeds width of 120
	if err := task.Write(path, tk); err != nil {
		t.Fatalf("writing task: %v", err)
	}

	b = sendKey(b, "r")
	b = sendKey(b, "enter")
	v := b.View()

	// No line should exceed terminal width (measure visual width, not raw bytes).
	for i, line := range strings.Split(v, "\n") {
		visual := stripANSI(line)
		if len(visual) > 120 {
			t.Errorf("line %d exceeds width 120: len=%d", i, len(visual))
		}
	}
}

// --- Bug #183: Long task titles don't wrap in detail view ---

func TestBoard_DetailTitleWraps(t *testing.T) {
	b, cfg := setupTestBoard(t)

	// Give task #1 a title that exceeds the 120-char terminal width.
	longTitle := "This is a very long task title that absolutely should not be clipped or truncated when displayed in the detail view pane"
	path, err := task.FindByID(cfg.TasksPath(), 1)
	if err != nil {
		t.Fatalf("finding task: %v", err)
	}
	tk, err := task.Read(path)
	if err != nil {
		t.Fatalf("reading task: %v", err)
	}
	tk.Title = longTitle
	if err := task.Write(path, tk); err != nil {
		t.Fatalf("writing task: %v", err)
	}

	// Navigate to detail view of task #1.
	b = sendKey(b, "r")
	b = sendKey(b, "enter")
	v := b.View()

	// 1. Every line must fit within the terminal width.
	// Use rune count (not byte length) so multi-byte chars like ─ are measured correctly.
	for i, line := range strings.Split(v, "\n") {
		visual := stripANSI(line)
		if runeLen := len([]rune(visual)); runeLen > 120 {
			t.Errorf("line %d exceeds width 120: runes=%d %q", i, runeLen, visual)
		}
	}

	// 2. The full title must appear across the wrapped lines.
	// Pick a word from the end of the title that would be clipped if not wrapped.
	const tailWord = "pane"
	if !containsStr(v, tailWord) {
		t.Errorf("detail view should show %q (end of long title), but it was clipped; got:\n%s", tailWord, stripANSI(v))
	}
}

// --- Bug #58: Column headers disappear when scrolling ---

func TestBoard_ScrollHeaderVisible(t *testing.T) {
	b, _ := setupManyTasksBoard(t)
	// Use height 24 where indicators cause overflow.
	b.Update(tea.WindowSizeMsg{Width: 100, Height: 24})

	// Navigate to done column (index 4).
	for range 4 {
		b = sendKey(b, "l")
	}
	// Scroll down to trigger both up and down indicators.
	for range 5 {
		b = sendKey(b, "j")
	}
	v := b.View()

	// Total output lines must not exceed terminal height.
	lines := strings.Split(v, "\n")
	if len(lines) > 24 {
		t.Errorf("output has %d lines, exceeds terminal height 24", len(lines))
	}

	// Header row should be the first line and contain all column names.
	if len(lines) > 0 && !containsStr(lines[0], "done") {
		t.Errorf("expected 'done' header on first line, got %q", lines[0])
	}
}

// --- TUI title_lines config ---

// setupTestBoardWithTitleLines creates a board with configurable title lines.
func setupTestBoardWithTitleLines(t *testing.T, titleLines int) (*tui.Board, *config.Config) { //nolint:unparam // config may be needed by future tests
	t.Helper()

	dir := t.TempDir()
	kanbanDir := filepath.Join(dir, "kanban")
	tasksDir := filepath.Join(kanbanDir, "tasks")

	if err := os.MkdirAll(tasksDir, 0o750); err != nil {
		t.Fatalf("creating dirs: %v", err)
	}

	cfg := config.NewDefault("Title Lines Test")
	cfg.TUI.TitleLines = titleLines
	cfg.SetDir(kanbanDir)
	if err := cfg.Save(); err != nil {
		t.Fatalf("saving config: %v", err)
	}

	tasks := []struct {
		id       int
		title    string
		status   string
		priority string
	}{
		{1, "Implement user authentication with OAuth2 and SAML support", "backlog", "high"},
		{2, "Fix database connection pooling issue under heavy load", "backlog", "medium"},
		{3, "Add comprehensive integration test suite for the API", "in-progress", "high"},
	}

	for _, tt := range tasks {
		tk := &task.Task{
			ID:       tt.id,
			Title:    tt.title,
			Status:   tt.status,
			Priority: tt.priority,
			Updated:  testRefTime,
		}
		path := filepath.Join(tasksDir, task.GenerateFilename(tt.id, tt.title))
		if err := task.Write(path, tk); err != nil {
			t.Fatalf("writing task: %v", err)
		}
	}

	b := tui.NewBoard(cfg)
	b.SetNow(testNow)
	b.Update(tea.WindowSizeMsg{Width: 80, Height: 30})

	return b, cfg
}

// setupTestBoardWithSort creates an empty board whose config sets the
// initial sort field and direction.
func setupTestBoardWithSort(t *testing.T, sortField string, sortReverse *bool) *tui.Board {
	t.Helper()

	dir := t.TempDir()
	kanbanDir := filepath.Join(dir, "kanban")
	tasksDir := filepath.Join(kanbanDir, "tasks")

	if err := os.MkdirAll(tasksDir, 0o750); err != nil {
		t.Fatalf("creating dirs: %v", err)
	}

	cfg := config.NewDefault("Sort Test")
	cfg.TUI.SortField = sortField
	cfg.TUI.SortReverse = sortReverse
	cfg.SetDir(kanbanDir)
	if err := cfg.Save(); err != nil {
		t.Fatalf("saving config: %v", err)
	}

	b := tui.NewBoard(cfg)
	b.SetNow(testNow)
	b.Update(tea.WindowSizeMsg{Width: 120, Height: 40})

	return b
}

func TestBoard_TitleLines1_DefaultBehavior(t *testing.T) {
	b, _ := setupTestBoard(t)
	v := b.View()
	if !containsStr(v, "Task A") {
		t.Error("expected Task A in default title_lines=1 view")
	}
}

func TestBoard_TitleLines2_WrapsLongTitle(t *testing.T) {
	b, _ := setupTestBoardWithTitleLines(t, 2)
	v := b.View()

	// Title should be visible (at least the first part).
	if !containsStr(v, "Implement") {
		t.Error("expected title visible in title_lines=2 view")
	}
}

func TestBoard_TitleLines2_MoreTitleVisible(t *testing.T) {
	// With title_lines=2, more of the title should be shown vs title_lines=1.
	b1, _ := setupTestBoardWithTitleLines(t, 1)
	b2, _ := setupTestBoardWithTitleLines(t, 2)

	v1 := b1.View()
	v2 := b2.View()

	// "SAML" is near the end of the first task title. With 2 lines
	// and 80-width columns, it should be visible in the 2-line version.
	if containsStr(v1, "SAML") && !containsStr(v2, "SAML") {
		t.Error("expected title_lines=2 to show at least as much title as title_lines=1")
	}
}

func TestBoard_TitleLines2_ContinuationUsesFullWidth(t *testing.T) {
	b, _ := setupTestBoardWithTitleLines(t, 2)
	// Use a wider terminal so continuation lines have enough room to show content.
	b.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	v := b.View()

	// "authentication" is on the continuation line. With full-width wrapping,
	// it should appear. Without full-width (old behavior), the ID-prefix
	// indentation would steal space and truncate it further.
	if !containsStr(v, "authentication") {
		t.Error("expected 'authentication' visible on continuation line (full-width wrap)")
	}
}

func TestBoard_ScrollWithTitleLines2(t *testing.T) {
	b, _ := setupTestBoardWithTitleLines(t, 2)
	// Small terminal to force scrolling math changes.
	b.Update(tea.WindowSizeMsg{Width: 80, Height: 15})

	b = sendKey(b, "j")
	v := b.View()

	lines := strings.Split(v, "\n")
	const termHeight = 15
	if len(lines) > termHeight {
		t.Errorf("output has %d lines, exceeds terminal height %d", len(lines), termHeight)
	}
}

// --- Coverage improvement tests ---

func TestBoard_Init(t *testing.T) {
	b, _ := setupTestBoard(t)
	cmd := b.Init()
	if cmd == nil {
		t.Error("expected Init() to return a tick command")
	}
}

func TestBoard_WatchPaths(t *testing.T) {
	b, cfg := setupTestBoard(t)
	paths := b.WatchPaths()

	// Default config has TasksDir="tasks", so Dir() != TasksPath() → 2 paths.
	if len(paths) != 2 {
		t.Fatalf("expected 2 watch paths, got %d: %v", len(paths), paths)
	}
	if paths[0] != cfg.TasksPath() {
		t.Errorf("expected first path to be tasks path %q, got %q", cfg.TasksPath(), paths[0])
	}
	if paths[1] != cfg.Dir() {
		t.Errorf("expected second path to be kanban dir %q, got %q", cfg.Dir(), paths[1])
	}
}

func TestBoard_ReloadMsg(t *testing.T) {
	b, cfg := setupTestBoard(t)

	// Create an external task that won't show up without reload.
	tk := &task.Task{
		ID:       10,
		Title:    "Reload Test Task",
		Status:   "todo",
		Priority: "medium",
		Updated:  testRefTime,
	}
	path := filepath.Join(cfg.TasksPath(), task.GenerateFilename(10, "Reload Test Task"))
	if err := task.Write(path, tk); err != nil {
		t.Fatalf("writing task: %v", err)
	}

	// Before ReloadMsg, the new task shouldn't be visible.
	v := b.View()
	if containsStr(v, "Reload Test Task") {
		t.Error("expected new task NOT visible before ReloadMsg")
	}

	// Send ReloadMsg.
	m, _ := b.Update(tui.ReloadMsg{})
	b = m.(*tui.Board)

	v = b.View()
	if !containsStr(v, "Reload Test Task") {
		t.Error("expected new task visible after ReloadMsg")
	}
}

func TestBoard_ReloadMsg_RefreshesDetailView(t *testing.T) {
	b, cfg := setupTestBoard(t)

	// Open detail view for Task A (ID=1).
	b = sendKey(b, "enter")
	v := b.View()
	if !containsStr(v, "Task A") {
		t.Fatal("expected detail view showing Task A")
	}

	// Modify task on disk (simulating external CLI edit).
	path, err := task.FindByID(cfg.TasksPath(), 1)
	if err != nil {
		t.Fatalf("finding task: %v", err)
	}
	tk, err := task.Read(path)
	if err != nil {
		t.Fatalf("reading task: %v", err)
	}
	tk.Title = "Task A Updated"
	if err := task.Write(path, tk); err != nil {
		t.Fatalf("writing task: %v", err)
	}

	// Before reload, detail still shows old title.
	v = b.View()
	if containsStr(v, "Task A Updated") {
		t.Error("expected old title before ReloadMsg")
	}

	// Send ReloadMsg — detail view should refresh.
	m, _ := b.Update(tui.ReloadMsg{})
	b = m.(*tui.Board)

	v = b.View()
	if !containsStr(v, "Task A Updated") {
		t.Error("expected updated title after ReloadMsg in detail view")
	}
}

func TestBoard_ReloadMsg_ClosesDetailOnDelete(t *testing.T) {
	b, cfg := setupTestBoard(t)

	// Open detail view for Task A (ID=1).
	b = sendKey(b, "enter")
	v := b.View()
	if !containsStr(v, "Task A") {
		t.Fatal("expected detail view showing Task A")
	}

	// Delete the task file on disk.
	path, err := task.FindByID(cfg.TasksPath(), 1)
	if err != nil {
		t.Fatalf("finding task: %v", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatalf("removing task file: %v", err)
	}

	// Send ReloadMsg — should close detail view and return to board.
	m, _ := b.Update(tui.ReloadMsg{})
	b = m.(*tui.Board)

	v = b.View()
	// Should be back on board view (showing column headers, not detail).
	if containsStr(v, "Task A") {
		t.Error("expected Task A not visible after deletion")
	}
	// Board should still show other tasks.
	if !containsStr(v, "Task C") {
		t.Error("expected other tasks still visible on board")
	}
}

func TestBoard_UnknownMsg(t *testing.T) {
	b, _ := setupTestBoard(t)
	vBefore := b.View()

	// Send an unknown message type.
	type customMsg struct{}
	m, cmd := b.Update(customMsg{})
	b = m.(*tui.Board)

	if cmd != nil {
		t.Error("expected nil cmd for unknown message")
	}
	if b.View() != vBefore {
		t.Error("expected board unchanged after unknown message")
	}
}

// setupMetadataBoard creates a board with a single task that has all metadata fields populated.
func setupMetadataBoard(t *testing.T) *tui.Board {
	t.Helper()

	dir := t.TempDir()
	kanbanDir := filepath.Join(dir, "kanban")
	tasksDir := filepath.Join(kanbanDir, "tasks")
	if err := os.MkdirAll(tasksDir, 0o750); err != nil {
		t.Fatalf("creating dirs: %v", err)
	}

	cfg := config.NewDefault("Metadata Board")
	cfg.SetDir(kanbanDir)
	if err := cfg.Save(); err != nil {
		t.Fatalf("saving config: %v", err)
	}

	started := testRefTime.Add(-1 * time.Hour)
	completed := testRefTime
	claimedAt := testRefTime.Add(-30 * time.Minute)
	due := date.New(2026, 3, 15)
	parentID := 42

	tk := &task.Task{
		ID:          1,
		Title:       "Full Metadata Task",
		Status:      "in-progress",
		Priority:    "high",
		Assignee:    "alice",
		Tags:        []string{"backend", "urgent"},
		Due:         &due,
		Estimate:    "2h",
		Started:     &started,
		Completed:   &completed,
		Blocked:     true,
		BlockReason: "waiting on API",
		ClaimedBy:   "agent-1",
		ClaimedAt:   &claimedAt,
		Class:       "expedite",
		Parent:      &parentID,
		DependsOn:   []int{10, 20},
		Updated:     testRefTime,
	}
	path := filepath.Join(tasksDir, task.GenerateFilename(1, "Full Metadata Task"))
	if err := task.Write(path, tk); err != nil {
		t.Fatalf("writing task: %v", err)
	}

	b := tui.NewBoard(cfg)
	b.SetNow(testNow)
	b.Update(tea.WindowSizeMsg{Width: 120, Height: 50})
	return b
}

func TestBoard_DetailShowsAllMetadata(t *testing.T) {
	b := setupMetadataBoard(t)

	// Navigate to in-progress column (index 2).
	b = sendKey(b, "l") // → todo
	b = sendKey(b, "l") // → in-progress

	// Enter detail view.
	b = sendSpecialKey(b, tea.KeyEnter)
	v := b.View()

	checks := []struct {
		label string
		want  string
	}{
		{"Assignee", "alice"},
		{"Tags", "backend"},
		{"Due", "2026-03-15"},
		{"Estimate", "2h"},
		{"Class", "expedite"},
		{"Parent", "missing parent #42"},
		{"DependsOn", "#10"},
		{"DependsOn2", "#20"},
		{"ClaimedBy", "agent-1"},
		{"ClaimedAt", "Claimed at:"},
		{"Started", "Started:"},
		{"Completed", "Completed:"},
		{"Duration", "Duration:"},
		{"Blocked", "BLOCKED:"},
		{"BlockReason", "waiting on API"},
	}
	for _, c := range checks {
		if !containsStr(v, c.want) {
			t.Errorf("expected %s field with %q in detail view", c.label, c.want)
		}
	}
	if containsStr(v, "Parent:") {
		t.Errorf("detail view should replace the old parent metadata field:\n%s", v)
	}
}

func setupParentChildrenBoard(t *testing.T) *tui.Board {
	t.Helper()
	return setupParentChildrenBoardWithConfig(t, nil)
}

func setupParentChildrenBoardWithConfig(t *testing.T, configure func(*config.Config)) *tui.Board {
	t.Helper()

	dir := t.TempDir()
	kanbanDir := filepath.Join(dir, "kanban")
	tasksDir := filepath.Join(kanbanDir, "tasks")
	if err := os.MkdirAll(tasksDir, 0o750); err != nil {
		t.Fatalf("creating dirs: %v", err)
	}

	cfg := config.NewDefault("Parent Children Board")
	if configure != nil {
		configure(cfg)
	}
	cfg.SetDir(kanbanDir)
	if err := cfg.Save(); err != nil {
		t.Fatalf("saving config: %v", err)
	}

	parentID := 1
	childID := 2
	archivedParentID := 4
	tasks := []*task.Task{
		{ID: 1, Title: "Epic Alpha", Status: "backlog", Priority: "critical", Updated: testRefTime},
		{ID: 3, Title: "Done child", Status: "done", Priority: "medium", Parent: &parentID, Updated: testRefTime},
		{ID: 2, Title: "Backlog child", Status: "backlog", Priority: "low", Parent: &parentID, Updated: testRefTime},
		{ID: 4, Title: "Archived child", Status: "archived", Priority: "medium", Parent: &parentID, Updated: testRefTime},
		{ID: 5, Title: "Grandchild", Status: "todo", Priority: "medium", Parent: &childID, Updated: testRefTime},
		{ID: 6, Title: "Child of archived parent", Status: "todo", Priority: "medium", Parent: &archivedParentID, Updated: testRefTime},
	}
	for _, tk := range tasks {
		path := filepath.Join(tasksDir, task.GenerateFilename(tk.ID, tk.Title))
		if err := task.Write(path, tk); err != nil {
			t.Fatalf("writing task: %v", err)
		}
	}

	b := tui.NewBoard(cfg)
	b.SetNow(testNow)
	b.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	return b
}

func TestBoard_DetailShowsResolvedParentAsUpwardRelation(t *testing.T) {
	b := setupParentChildrenBoard(t)
	b = sendKey(b, "j") // select task #2 beneath its parent in backlog
	b = sendSpecialKey(b, tea.KeyEnter)
	v := b.View()

	if !containsStr(v, "↑ #1 [backlog] Epic Alpha") {
		t.Errorf("detail view missing resolved parent relation:\n%s", v)
	}
	if containsStr(v, "Parent:") {
		t.Errorf("detail view should replace the old parent metadata field:\n%s", v)
	}
}

func TestBoard_DetailCanResolveArchivedParent(t *testing.T) {
	b := setupParentChildrenBoard(t)
	b = sendKey(b, "/")
	for _, r := range "Child of archived parent" {
		b = sendKey(b, string(r))
	}
	b = sendSpecialKey(b, tea.KeyEnter)
	b = sendKey(b, "l") // move from the now-empty backlog column to todo
	b = sendSpecialKey(b, tea.KeyEnter)
	v := b.View()

	if !containsStr(v, "↑ #4 [archived] Archived child") {
		t.Errorf("detail view should resolve an archived parent:\n%s", v)
	}
}

func TestBoard_DetailShowsDirectActiveChildrenAndRollup(t *testing.T) {
	b := setupParentChildrenBoard(t)
	b = sendKey(b, "enter")
	v := b.View()

	for _, want := range []string{
		"Children (1/2 done)",
		"├─ #2 [backlog] Backlog child",
		"└─ #3 [done] Done child",
	} {
		if !containsStr(v, want) {
			t.Errorf("detail view missing %q:\n%s", want, v)
		}
	}
	for _, unwanted := range []string{"Archived child", "Grandchild"} {
		if containsStr(v, unwanted) {
			t.Errorf("detail view should not contain %q:\n%s", unwanted, v)
		}
	}
}

func TestBoard_DetailChildrenIgnoreActiveSearchFilter(t *testing.T) {
	b := setupParentChildrenBoard(t)
	b = sendKey(b, "/")
	for _, r := range "Epic Alpha" {
		b = sendKey(b, string(r))
	}
	b = sendSpecialKey(b, tea.KeyEnter) // keep the search filter
	b = sendSpecialKey(b, tea.KeyEnter) // open the matching parent
	v := b.View()

	if !containsStr(v, "Backlog child") || !containsStr(v, "Done child") {
		t.Errorf("detail children should not be hidden by the board search filter:\n%s", v)
	}
}

func TestBoard_DetailScrollUp(t *testing.T) {
	b, cfg := setupTestBoard(t)
	addLongBodyToTask(t, cfg, 1, 50)
	b = sendKey(b, "r")     // refresh
	b = sendKey(b, "enter") // detail

	// Scroll down 20 lines.
	for range 20 {
		b = sendKey(b, "j")
	}
	vDown := b.View()

	// Scroll back up 20 lines (back to top).
	for range 20 {
		b = sendKey(b, "k")
	}
	vUp := b.View()

	// After scrolling back up fully, the title should be visible again.
	if !containsStr(vUp, "Task #1") {
		t.Error("expected Task #1 visible after scrolling back up")
	}
	// The view should differ from the scrolled-down position.
	if vDown == vUp {
		t.Error("expected different view after scrolling up")
	}
}

func TestBoard_DetailScrollUpAtTop(t *testing.T) {
	b, cfg := setupTestBoard(t)
	addLongBodyToTask(t, cfg, 1, 50)
	b = sendKey(b, "r")
	b = sendKey(b, "enter")

	// Press k at the top — should be a no-op.
	b = sendKey(b, "k")
	v := b.View()

	if !containsStr(v, "Task #1") {
		t.Error("expected Task #1 still visible after k at top")
	}
}

func TestBoard_DetailScrollToTop(t *testing.T) {
	b, cfg := setupTestBoard(t)
	addLongBodyToTask(t, cfg, 1, 50)
	b = sendKey(b, "r")
	b = sendKey(b, "enter")

	// Scroll down far.
	for range 20 {
		b = sendKey(b, "j")
	}
	// Press g to jump to top.
	b = sendKey(b, "g")
	v := b.View()

	if !containsStr(v, "Task #1") {
		t.Error("expected Task #1 visible after pressing g")
	}
}

func TestBoard_DetailScrollToBottom(t *testing.T) {
	b, cfg := setupTestBoard(t)
	addLongBodyToTask(t, cfg, 1, 50)
	b = sendKey(b, "r")
	b = sendKey(b, "enter")

	// Press G to jump to bottom.
	b = sendKey(b, "G")
	v := b.View()

	// Last body lines should be visible.
	if !containsStr(v, "Body line 50") {
		t.Error("expected last body line visible after pressing G")
	}
	// Title should be scrolled out.
	if containsStr(v, "Task #1") {
		t.Error("expected title scrolled out after pressing G")
	}
}

func TestBoard_DetailScrollClampsPastEnd(t *testing.T) {
	// Bug #171: Pressing j past the end of content kept incrementing the
	// stored scroll offset without clamping. Pressing k then required
	// undoing all the overshoot before the view started scrolling back.
	b, cfg := setupTestBoard(t)
	const bodyLines = 50
	addLongBodyToTask(t, cfg, 1, bodyLines)
	b = sendKey(b, "r")
	b = sendKey(b, "enter")

	// Jump to bottom and capture the view.
	b = sendKey(b, "G")
	bottomView := b.View()

	// Press j many more times past the end.
	const overshoot = 30
	for range overshoot {
		b = sendKey(b, "j")
	}

	// View should still show the same bottom content (no further scrolling).
	overshootView := b.View()
	if overshootView != bottomView {
		t.Error("pressing j past the end changed the view — scroll offset is not clamped")
	}

	// Press k once — should immediately scroll up by one line.
	b = sendKey(b, "k")
	afterUp := b.View()
	if afterUp == bottomView {
		t.Error("pressing k after overshoot did not scroll up — stored offset was not clamped")
	}
}

func TestBoard_DetailExitBackspace(t *testing.T) {
	b, _ := setupTestBoard(t)

	b = sendKey(b, "enter") // detail view
	v := b.View()
	if !containsStr(v, "Status:") {
		t.Fatal("expected detail view")
	}

	b = sendSpecialKey(b, tea.KeyBackspace) // exit detail
	v = b.View()
	if containsStr(v, "Press q/esc to go back") {
		t.Error("expected to return to board view after backspace")
	}
}

func TestBoard_DetailUnescapesBody(t *testing.T) {
	b, cfg := setupTestBoard(t)

	// Set body with literal escape sequences (as a CLI --body flag would produce).
	path, err := task.FindByID(cfg.TasksPath(), 1)
	if err != nil {
		t.Fatalf("finding task: %v", err)
	}
	tk, err := task.Read(path)
	if err != nil {
		t.Fatalf("reading task: %v", err)
	}
	tk.Body = `first line\nsecond line\tindented`
	if err := task.Write(path, tk); err != nil {
		t.Fatalf("writing task: %v", err)
	}

	b = sendKey(b, "r")     // refresh
	b = sendKey(b, "enter") // open detail
	v := b.View()

	// The literal \n should have been rendered as a newline, producing two lines.
	if containsStr(v, `\n`) {
		t.Error("literal \\n should not appear in rendered output")
	}
	if !containsStr(v, "first line") {
		t.Error("expected 'first line' in output")
	}
	if !containsStr(v, "second line") {
		t.Error("expected 'second line' in output")
	}
}

func TestBoard_DetailRendersMarkdown(t *testing.T) {
	b, cfg := setupTestBoard(t)

	path, err := task.FindByID(cfg.TasksPath(), 1)
	if err != nil {
		t.Fatalf("finding task: %v", err)
	}
	tk, err := task.Read(path)
	if err != nil {
		t.Fatalf("reading task: %v", err)
	}
	tk.Body = "## Overview\n\nThis is **bold** text and `inline code`.\n\n- Item one\n- Item two"
	if err := task.Write(path, tk); err != nil {
		t.Fatalf("writing task: %v", err)
	}

	b = sendKey(b, "r")     // refresh
	b = sendKey(b, "enter") // open detail
	v := b.View()

	// Markdown bold markers should be stripped by glamour rendering.
	if containsStr(v, "**bold**") {
		t.Error("raw **bold** markers should not appear in rendered output")
	}
	// Content should still be present.
	if !containsStr(v, "bold") {
		t.Error("expected 'bold' text in output")
	}
	// Backtick markers should be stripped.
	if containsStr(v, "`inline code`") {
		t.Error("raw backtick markers should not appear in rendered output")
	}
	if !containsStr(v, "inline code") {
		t.Error("expected 'inline code' in output")
	}
	// Bullet list items rendered (glamour converts - to •).
	if !containsStr(v, "Item one") {
		t.Error("expected 'Item one' in output")
	}
	if !containsStr(v, "Item two") {
		t.Error("expected 'Item two' in output")
	}
}

func TestBoard_DetailHyphenWrapNoOrphans(t *testing.T) {
	// Bug #173: Glamour word wrapper breaks at hyphens, creating short orphan
	// lines (e.g. "index-" alone on a line). Pre-processing with non-breaking
	// hyphens prevents this.
	b, cfg := setupTestBoard(t)
	// Width 90 produces a 6-char orphan "index-" without the fix.
	const testWidth = 90
	b.Update(tea.WindowSizeMsg{Width: testWidth, Height: 40})

	path, err := task.FindByID(cfg.TasksPath(), 1)
	if err != nil {
		t.Fatalf("finding task: %v", err)
	}
	tk, err := task.Read(path)
	if err != nil {
		t.Fatalf("reading task: %v", err)
	}
	tk.Body = "Added workflow: 20260212_ddq_source_documents_annotation-doc-metadata-first300-chunk-index-eval with config-driven evaluation phase."
	if err := task.Write(path, tk); err != nil {
		t.Fatalf("writing task: %v", err)
	}

	b = sendKey(b, "r")
	b = sendKey(b, "enter")
	v := b.View()

	// Check that no line is an orphan fragment (very short non-empty,
	// non-hint line in the middle of the output).
	viewLines := strings.Split(v, "\n")
	const minFragLen = 10 // orphan threshold
	for i, line := range viewLines {
		// Strip ANSI first, then trim, to correctly measure visible content.
		stripped := strings.TrimSpace(stripANSI(line))
		// Skip empty lines, the last line (hint bar), and lines with
		// structural content (labels, separators).
		if stripped == "" || i >= len(viewLines)-1 {
			continue
		}
		if strings.HasPrefix(stripped, "─") || strings.Contains(stripped, ":") {
			continue
		}
		if len(stripped) > 0 && len(stripped) < minFragLen {
			t.Errorf("line %d is a short orphan fragment (%d chars): %q", i, len(stripped), stripped)
		}
	}
}

func TestBoard_TruncateUnicodeArrow(t *testing.T) {
	// Bug #173 (additional): truncate() uses byte length instead of display
	// width, so multi-byte characters like → (3 bytes, 1 display cell) cause
	// over-truncation and potential UTF-8 corruption.
	b, cfg := setupTestBoard(t)
	const testWidth = 80
	b.Update(tea.WindowSizeMsg{Width: testWidth, Height: 40})

	path, err := task.FindByID(cfg.TasksPath(), 1)
	if err != nil {
		t.Fatalf("finding task: %v", err)
	}
	tk, err := task.Read(path)
	if err != nil {
		t.Fatalf("reading task: %v", err)
	}
	tk.Body = "Pipeline: retriever→formatter→prompt chain creation."
	if err := task.Write(path, tk); err != nil {
		t.Fatalf("writing task: %v", err)
	}

	b = sendKey(b, "r")
	b = sendKey(b, "enter")
	v := b.View()

	// The arrows should be preserved intact — not corrupted by byte slicing.
	if !containsStr(v, "retriever→formatter→prompt") {
		// Check if the text is there but arrows got corrupted.
		if containsStr(v, "retriever") && !containsStr(v, "→") {
			t.Error("Unicode arrows (→) were corrupted — likely byte-sliced mid-character")
		} else if !containsStr(v, "retriever") {
			t.Error("expected body content in detail view")
		}
	}
}

func TestBoard_MoveDialogCursorUp(t *testing.T) {
	b, cfg := setupTestBoard(t)

	// Task 1 is in backlog (index 0). Open move dialog.
	b = sendKey(b, "m")
	// Cursor starts at index 0 (backlog). Move down twice to in-progress (index 2).
	b = sendKey(b, "j") // → todo (1)
	b = sendKey(b, "j") // → in-progress (2)
	// Move back up once to todo (index 1).
	b = sendKey(b, "k") // → todo (1)
	// Confirm.
	_ = sendKey(b, "enter")

	// Verify the task moved to todo.
	path, err := task.FindByID(cfg.TasksPath(), 1)
	if err != nil {
		t.Fatalf("finding task: %v", err)
	}
	tk, err := task.Read(path)
	if err != nil {
		t.Fatalf("reading task: %v", err)
	}
	if tk.Status != "todo" {
		t.Errorf("expected status 'todo', got %q", tk.Status)
	}
}

func TestBoard_MoveSameStatus(t *testing.T) {
	b, cfg := setupTestBoard(t)

	// Task 1 is in backlog. Open move dialog and press enter immediately
	// (cursor starts on "backlog", the current status).
	b = sendKey(b, "m")
	_ = sendKey(b, "enter")

	// Task should still be in backlog.
	path, err := task.FindByID(cfg.TasksPath(), 1)
	if err != nil {
		t.Fatalf("finding task: %v", err)
	}
	tk, err := task.Read(path)
	if err != nil {
		t.Fatalf("reading task: %v", err)
	}
	if tk.Status != "backlog" {
		t.Errorf("expected status 'backlog' (unchanged), got %q", tk.Status)
	}
}

func TestBoard_MoveNextAtLast(t *testing.T) {
	b, _ := setupTestBoard(t)

	// Navigate to done column (index 4): backlog → todo → in-progress → review → done.
	for range 4 {
		b = sendKey(b, "l")
	}
	// Press N on a task in "done" (last status).
	b = sendKey(b, "n")
	v := b.View()

	if !containsStr(v, "already at the last status") {
		t.Error("expected error message when trying to move next past last status")
	}
}

func TestBoard_MoveNextEmptyColumn(t *testing.T) {
	b, _ := setupTestBoard(t)

	// Navigate to todo column (index 1, empty in setupTestBoard).
	b = sendKey(b, "l")
	// Press N — should not panic.
	b = sendKey(b, "n")
	v := b.View()

	// Just verify it renders without panic.
	if v == "" {
		t.Error("expected non-empty view")
	}
}

func TestBoard_MovePrevEmptyColumn(t *testing.T) {
	b, _ := setupTestBoard(t)

	// Navigate to todo column (index 1, empty).
	b = sendKey(b, "l")
	// Press P — should not panic.
	b = sendKey(b, "p")
	v := b.View()

	if v == "" {
		t.Error("expected non-empty view")
	}
}

func TestBoard_RaisePriority(t *testing.T) {
	b, cfg := setupTestBoard(t)

	// Task A (ID 1) starts at "high" priority. Press + to raise to "critical".
	b = sendKey(b, "+")

	path, err := task.FindByID(cfg.TasksPath(), 1)
	if err != nil {
		t.Fatalf("finding task: %v", err)
	}
	tk, err := task.Read(path)
	if err != nil {
		t.Fatalf("reading task: %v", err)
	}
	if tk.Priority != priorityCritical {
		t.Errorf("expected priority 'critical', got %q", tk.Priority)
	}

	_ = b.View()
}

func TestBoard_RaisePriorityPreservesUnknownFrontmatter(t *testing.T) {
	_, cfg := setupTestBoard(t)
	path, err := task.FindByID(cfg.TasksPath(), 1)
	if err != nil {
		t.Fatalf("finding task: %v", err)
	}
	data, err := os.ReadFile(path) //nolint:gosec // test-owned temporary path
	if err != nil {
		t.Fatal(err)
	}
	content := string(data)
	closing := strings.LastIndex(content, "---\n")
	if closing <= 0 {
		t.Fatalf("task has no closing frontmatter delimiter:\n%s", content)
	}
	content = content[:closing] + "custom_value: retained\nhuge: 18446744073709551617\ncustom_tagged: !integration 001\n" + content[closing:]
	if err = os.WriteFile(path, []byte(content), 0o600); err != nil { //nolint:gosec,nolintlint // test-owned temporary path
		t.Fatal(err)
	}

	b := tui.NewBoard(cfg)
	b.SetNow(testNow)
	b.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	_ = sendKey(b, "+")

	written, err := os.ReadFile(path) //nolint:gosec // test-owned temporary path
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(written), "custom_value: retained") {
		t.Errorf("priority change removed custom_value:\n%s", written)
	}
	for _, want := range []string{"huge: 18446744073709551617", "custom_tagged: !integration 001"} {
		if !strings.Contains(string(written), want) {
			t.Errorf("priority change did not retain %q:\n%s", want, written)
		}
	}
}

func TestBoard_LowerPriority(t *testing.T) {
	b, cfg := setupTestBoard(t)

	// Task A (ID 1) starts at "high" priority. Press - to lower to "medium".
	b = sendKey(b, "-")

	path, err := task.FindByID(cfg.TasksPath(), 1)
	if err != nil {
		t.Fatalf("finding task: %v", err)
	}
	tk, err := task.Read(path)
	if err != nil {
		t.Fatalf("reading task: %v", err)
	}
	if tk.Priority != "medium" {
		t.Errorf("expected priority 'medium', got %q", tk.Priority)
	}

	_ = b.View()
}

func TestBoard_RaisePriorityWithEquals(t *testing.T) {
	b, cfg := setupTestBoard(t)

	// Task A (ID 1) starts at "high" priority. Press = to raise to "critical".
	b = sendKey(b, "=")

	path, err := task.FindByID(cfg.TasksPath(), 1)
	if err != nil {
		t.Fatalf("finding task: %v", err)
	}
	tk, err := task.Read(path)
	if err != nil {
		t.Fatalf("reading task: %v", err)
	}
	if tk.Priority != priorityCritical {
		t.Errorf("expected priority 'critical', got %q", tk.Priority)
	}

	_ = b.View()
}

func TestBoard_LowerPriorityWithUnderscore(t *testing.T) {
	b, cfg := setupTestBoard(t)

	// Task A (ID 1) starts at "high" priority. Press _ to lower to "medium".
	b = sendKey(b, "_")

	path, err := task.FindByID(cfg.TasksPath(), 1)
	if err != nil {
		t.Fatalf("finding task: %v", err)
	}
	tk, err := task.Read(path)
	if err != nil {
		t.Fatalf("reading task: %v", err)
	}
	if tk.Priority != "medium" {
		t.Errorf("expected priority 'medium', got %q", tk.Priority)
	}

	_ = b.View()
}

func TestBoard_RaisePriorityAtMax(t *testing.T) {
	b, cfg := setupTestBoard(t)

	// Raise Task A to critical first.
	b = sendKey(b, "+")

	// Now try to raise again — should show error.
	b = sendKey(b, "+")
	v := b.View()
	if !containsStr(v, "already at the highest priority") {
		t.Error("expected error when raising priority past maximum")
	}

	// Verify it's still critical (not changed).
	path, err := task.FindByID(cfg.TasksPath(), 1)
	if err != nil {
		t.Fatalf("finding task: %v", err)
	}
	tk, err := task.Read(path)
	if err != nil {
		t.Fatalf("reading task: %v", err)
	}
	if tk.Priority != priorityCritical {
		t.Errorf("expected priority 'critical', got %q", tk.Priority)
	}
}

func TestBoard_LowerPriorityAtMin(t *testing.T) {
	b, _ := setupTestBoard(t)

	// Lower Task A from "high" → "medium" → "low".
	b = sendKey(b, "-")
	b = sendKey(b, "-")

	// Now at "low" — try to lower again.
	b = sendKey(b, "-")
	v := b.View()
	if !containsStr(v, "already at the lowest priority") {
		t.Error("expected error when lowering priority past minimum")
	}
}

func TestBoard_PriorityCursorFollows(t *testing.T) {
	b, cfg := setupTestBoard(t)

	// Backlog has Task A (high, row 0) and Task B (medium, row 1).
	// Sorted by priority descending: [Task A, Task B].
	// Lower Task A from "high" to "medium" — Task A now has same priority as Task B.
	// After re-sort, cursor should still be on Task A.
	b = sendKey(b, "-")
	b = sendKey(b, "-") // now "low"

	// Task A should now be below Task B (which is "medium").
	// The cursor should follow Task A to its new position (row 1).
	path, err := task.FindByID(cfg.TasksPath(), 1)
	if err != nil {
		t.Fatalf("finding task: %v", err)
	}
	tk, err := task.Read(path)
	if err != nil {
		t.Fatalf("reading task: %v", err)
	}
	if tk.Priority != "low" {
		t.Errorf("expected priority 'low', got %q", tk.Priority)
	}

	_ = b.View()
}

func TestBoard_PriorityEmptyColumn(t *testing.T) {
	b, _ := setupTestBoard(t)

	// Navigate to todo column (index 1, empty).
	b = sendKey(b, "l")
	// Press + — should not panic.
	b = sendKey(b, "+")
	v := b.View()

	if v == "" {
		t.Error("expected non-empty view")
	}
}

func TestBoard_DeleteTaskFileGone(t *testing.T) {
	b, cfg := setupTestBoard(t)

	// Open delete dialog for task 1.
	b = sendKey(b, "d")

	// Remove the task file behind the board's back.
	path, err := task.FindByID(cfg.TasksPath(), 1)
	if err != nil {
		t.Fatalf("finding task: %v", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatalf("removing task file: %v", err)
	}

	// Confirm delete — should hit the FindByID error path.
	b = sendKey(b, "y")
	v := b.View()

	if !containsStr(v, "task not found") {
		t.Error("expected 'task not found' error in view after file was removed")
	}
}

func TestBoard_ColumnWidthCapped(t *testing.T) {
	b, _ := setupTestBoard(t)

	// Set very wide terminal: 300 / 5 columns = 60, but max is 50.
	b.Update(tea.WindowSizeMsg{Width: 300, Height: 40})
	v := b.View()

	// The board should render without issues.
	if v == "" || v == viewLoading {
		t.Error("expected valid board view with wide terminal")
	}

	// Each column should be at most 50 chars wide. Check the header line.
	lines := strings.Split(v, "\n")
	if len(lines) > 0 {
		// With 5 columns at max 50 chars, total should be <= 250.
		if len(lines[0]) > 250 {
			t.Errorf("header line too wide: %d chars (max expected 250)", len(lines[0]))
		}
	}
}

func TestBoard_ScrollUpEnsureVisible(t *testing.T) {
	b, _ := setupManyTasksBoard(t)

	// Navigate to done column (index 4) which has 15 tasks.
	for range 4 {
		b = sendKey(b, "l")
	}
	// Scroll down to trigger scrollOff > 0.
	for range 10 {
		b = sendKey(b, "j")
	}

	// Now scroll back up — this should trigger the activeRow < scrollOff path.
	for range 10 {
		b = sendKey(b, "k")
	}
	v := b.View()

	// The first task in the done column should be visible after scrolling back.
	if !containsStr(v, "Done task 1") {
		t.Error("expected 'Done task 1' visible after scrolling back to top")
	}
}

func TestBoard_InitReturnsTickCmd(t *testing.T) {
	b, _ := setupTestBoard(t)
	cmd := b.Init()
	if cmd == nil {
		t.Fatal("Init() should return a tick command, got nil")
	}
}

func TestBoard_TickMsgUpdatesAge(t *testing.T) {
	b, _ := setupTestBoard(t)

	// Initial view shows "2h" because testNow is 2h after testRefTime.
	v1 := b.View()
	if !containsStr(v1, "2h") {
		t.Fatal("expected initial view to contain '2h' age")
	}

	// Advance the clock by 1 hour and send a tickMsg to trigger re-render.
	b.SetNow(func() time.Time { return testRefTime.Add(3 * time.Hour) })
	m, cmd := b.Update(tui.TickMsg{})
	b = m.(*tui.Board)

	// The tick handler should return a follow-up tick command.
	if cmd == nil {
		t.Fatal("tickMsg handler should return a follow-up tick command")
	}

	// View should now show "3h" instead of "2h".
	v2 := b.View()
	if !containsStr(v2, "3h") {
		t.Errorf("expected view to contain '3h' after clock advance, got:\n%s", v2)
	}
}

func TestBoard_ClaimOnSeparateLine(t *testing.T) {
	dir := t.TempDir()
	kanbanDir := filepath.Join(dir, "kanban")
	tasksDir := filepath.Join(kanbanDir, "tasks")

	if err := os.MkdirAll(tasksDir, 0o750); err != nil {
		t.Fatalf("creating dirs: %v", err)
	}

	cfg := config.NewDefault("Test Board")
	cfg.SetDir(kanbanDir)
	if err := cfg.Save(); err != nil {
		t.Fatalf("saving config: %v", err)
	}

	// Create a claimed task and an unclaimed task.
	for _, tt := range []struct {
		id        int
		title     string
		status    string
		priority  string
		claimedBy string
	}{
		{1, "Claimed task", "in-progress", "high", "agent-1"},
		{2, "Unclaimed task", "in-progress", "medium", ""},
	} {
		tk := &task.Task{
			ID:        tt.id,
			Title:     tt.title,
			Status:    tt.status,
			Priority:  tt.priority,
			ClaimedBy: tt.claimedBy,
			Updated:   testRefTime,
		}
		path := filepath.Join(tasksDir, task.GenerateFilename(tt.id, tt.title))
		if err := task.Write(path, tk); err != nil {
			t.Fatalf("writing task: %v", err)
		}
	}

	b := tui.NewBoard(cfg)
	b.SetNow(testNow)
	b.Update(tea.WindowSizeMsg{Width: 120, Height: 40})

	v := b.View()

	// Claim info must appear in the view.
	if !containsStr(v, "@agent-1") {
		t.Fatalf("expected @agent-1 in view, got:\n%s", v)
	}

	// The claim must be on a SEPARATE line from the priority.
	// No single line should contain both "high" and "@agent-1".
	for _, line := range strings.Split(v, "\n") {
		if findSubstring(line, "high") && findSubstring(line, "@agent-1") {
			t.Errorf("claim info should be on a separate line from priority, but found both on same line: %q", line)
		}
	}
}

func TestBoard_CardsDoNotRenderBlankPaddingLines(t *testing.T) {
	dir := t.TempDir()
	kanbanDir := filepath.Join(dir, "kanban")
	tasksDir := filepath.Join(kanbanDir, "tasks")

	if err := os.MkdirAll(tasksDir, 0o750); err != nil {
		t.Fatalf("creating dirs: %v", err)
	}

	cfg := config.NewDefault("Test Board")
	cfg.TUI.TitleLines = 2
	cfg.SetDir(kanbanDir)
	if err := cfg.Save(); err != nil {
		t.Fatalf("saving config: %v", err)
	}

	// Create a claimed and unclaimed task in the same column.
	for _, tt := range []struct {
		id        int
		title     string
		claimedBy string
	}{
		{1, "Claimed task", "agent-1"},
		{2, "Unclaimed task", ""},
	} {
		tk := &task.Task{
			ID:        tt.id,
			Title:     tt.title,
			Status:    "backlog",
			Priority:  "medium",
			ClaimedBy: tt.claimedBy,
			Updated:   testRefTime,
		}
		path := filepath.Join(tasksDir, task.GenerateFilename(tt.id, tt.title))
		if err := task.Write(path, tk); err != nil {
			t.Fatalf("writing task: %v", err)
		}
	}

	b := tui.NewBoard(cfg)
	b.SetNow(testNow)
	b.Update(tea.WindowSizeMsg{Width: 120, Height: 40})

	v := b.View()

	if !containsStr(v, "@agent-1") {
		t.Fatalf("expected @agent-1 in view, got:\n%s", v)
	}

	if containsStr(v, "│                      │") {
		t.Fatalf("expected no blank card content lines, got:\n%s", v)
	}
}

func TestBoard_DurationHiddenByConfig(t *testing.T) {
	dir := t.TempDir()
	kanbanDir := filepath.Join(dir, "kanban")
	tasksDir := filepath.Join(kanbanDir, "tasks")

	if err := os.MkdirAll(tasksDir, 0o750); err != nil {
		t.Fatalf("creating dirs: %v", err)
	}

	cfg := config.NewDefault("Test Board")
	cfg.SetDir(kanbanDir)
	if err := cfg.Save(); err != nil {
		t.Fatalf("saving config: %v", err)
	}

	// Create one task in "todo" (show_duration defaults to true/nil)
	// and one in "backlog" (show_duration=false by default).
	tasks := []struct {
		id     int
		title  string
		status string
	}{
		{1, "Backlog task", "backlog"},
		{2, "Todo task", statusTodo},
	}
	for _, tt := range tasks {
		tk := &task.Task{
			ID:       tt.id,
			Title:    tt.title,
			Status:   tt.status,
			Priority: "medium",
			Updated:  testRefTime,
		}
		path := filepath.Join(tasksDir, task.GenerateFilename(tt.id, tt.title))
		if err := task.Write(path, tk); err != nil {
			t.Fatalf("writing task: %v", err)
		}
	}

	b := tui.NewBoard(cfg)
	b.SetNow(testNow)
	b.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	v := b.View()

	// The view renders columns side-by-side. Check the details line of each card.
	// Backlog card should show "medium" without "2h".
	// Todo card should show "medium 2h".
	if !containsStr(v, "medium 2h") {
		t.Error("todo task should show 'medium 2h' (show_duration defaults to true)")
	}

	// Verify backlog card's details line contains just "medium" without age.
	// In the columnar view, the backlog card content shows "medium" followed by spaces
	// before the next column, while the todo card shows "medium 2h".
	lines := strings.Split(v, "\n")
	for _, line := range lines {
		// Find the line with "medium" inside box-drawing chars (card content line).
		// The backlog column comes first, so extract the first column's portion.
		if !findSubstring(line, "medium") {
			continue
		}
		// Split by the column separator "││" to isolate columns.
		parts := strings.SplitN(line, "││", 2)
		if len(parts) < 2 {
			continue
		}
		backlogPart := parts[0]
		todoPart := parts[1]

		// Backlog column should have "medium" but NOT "2h".
		if findSubstring(backlogPart, "medium") && findSubstring(backlogPart, "2h") {
			t.Error("backlog task should NOT show age duration (show_duration=false)")
		}
		// Todo column should have "medium" AND "2h".
		if findSubstring(todoPart, "medium") && !findSubstring(todoPart, "2h") {
			t.Error("todo task should show age duration (show_duration defaults to true)")
		}
	}
}

// --- Bug #130: Bottom line jumps when scrolling variable-height cards ---

// setupVariableHeightBoard creates a board with title_lines=3 and tasks that
// have varying title lengths, causing cards to have different heights.
func setupVariableHeightBoard(t *testing.T) *tui.Board {
	t.Helper()

	dir := t.TempDir()
	kanbanDir := filepath.Join(dir, "kanban")
	tasksDir := filepath.Join(kanbanDir, "tasks")

	if err := os.MkdirAll(tasksDir, 0o750); err != nil {
		t.Fatalf("creating dirs: %v", err)
	}

	cfg := config.NewDefault("Variable Height Test")
	const testTitleLines = 3
	cfg.TUI.TitleLines = testTitleLines
	cfg.SetDir(kanbanDir)
	if err := cfg.Save(); err != nil {
		t.Fatalf("saving config: %v", err)
	}

	// Tasks with varying title lengths → different card heights when title_lines=3.
	tasks := []struct {
		id       int
		title    string
		status   string
		priority string
	}{
		// Mix of short titles (1 line) and long titles (2-3 lines) to
		// produce variable card heights when title_lines=3.
		{1, "A", statusTodo, "high"},
		{2, "Implement comprehensive OAuth2 authentication with SAML support and multi-factor verification", statusTodo, "medium"},
		{3, "B", statusTodo, "low"},
		{4, "Design the database schema for the new microservice architecture and migration plan", statusTodo, "high"},
		{5, "C", statusTodo, "medium"},
		{6, "Set up CI pipeline with automated testing linting and deployment to staging environment", statusTodo, "low"},
		{7, "D", statusTodo, "high"},
		{8, "E", statusTodo, "medium"},
	}

	for _, tt := range tasks {
		tk := &task.Task{
			ID:       tt.id,
			Title:    tt.title,
			Status:   tt.status,
			Priority: tt.priority,
			Updated:  testRefTime,
		}
		path := filepath.Join(tasksDir, task.GenerateFilename(tt.id, tt.title))
		if err := task.Write(path, tk); err != nil {
			t.Fatalf("writing task: %v", err)
		}
	}

	b := tui.NewBoard(cfg)
	b.SetNow(testNow)
	b.Update(tea.WindowSizeMsg{Width: 100, Height: 20})
	return b
}

func TestBoard_BottomLineStableWhenScrolling(t *testing.T) {
	b := setupVariableHeightBoard(t)

	const termHeight = 20

	// Collect line counts as we scroll through all tasks.
	var lineCounts []int
	for i := 0; i < 8; i++ {
		v := b.View()
		lines := strings.Split(v, "\n")
		lineCounts = append(lineCounts, len(lines))

		if len(lines) != termHeight {
			t.Errorf("after %d scrolls: expected exactly %d lines, got %d",
				i, termHeight, len(lines))
		}
		b = sendKey(b, "j")
	}

	// All line counts must be identical (bottom line stays put).
	for i := 1; i < len(lineCounts); i++ {
		if lineCounts[i] != lineCounts[0] {
			t.Errorf("line count changed from %d to %d at scroll step %d — bottom line jumped",
				lineCounts[0], lineCounts[i], i)
		}
	}
}

func TestBoard_ScrollFollowsSelectedTask(t *testing.T) {
	// Bug #164: When scrolling down with variable-height cards, the selected
	// task can end up off-screen because ensureVisible() computes maxVis at
	// the old scrollOff and then adjusts scrollOff, but at the new offset
	// the visible card count may be smaller (taller cards + up indicator).
	//
	// Setup: 4 tasks in "todo" with distinct priorities (controlling sort
	// order). Task #4 (low priority, last in sort order) has a long title
	// that wraps to 3 lines at columnWidth=20 with title_lines=3.
	// Card heights: [4, 4, 4, 6].
	// Terminal 100x16 → budget=14, header=1, avail=13.
	//
	// At scrollOff=0: 3 short cards fit. When scrolling to the 4th task,
	// ensureVisible sets scrollOff=1, but at scrollOff=1 the up indicator
	// steals a line and the tall 4th card reduces maxVis to 2, leaving the
	// selected task off-screen.
	dir := t.TempDir()
	kanbanDir := filepath.Join(dir, "kanban")
	tasksDir := filepath.Join(kanbanDir, "tasks")

	if err := os.MkdirAll(tasksDir, 0o750); err != nil {
		t.Fatalf("creating dirs: %v", err)
	}

	cfg := config.NewDefault("Scroll Follow Test")
	const testTitleLines = 3
	cfg.TUI.TitleLines = testTitleLines
	cfg.SetDir(kanbanDir)
	if err := cfg.Save(); err != nil {
		t.Fatalf("saving config: %v", err)
	}

	// Distinct priorities → deterministic sort: critical, high, medium, low.
	// Task 4 (low, sorted last) has a long title → taller card.
	tasks := []struct {
		id       int
		title    string
		priority string
	}{
		{1, "Short A", priorityCritical},
		{2, "Short B", "high"},
		{3, "Short C", "medium"},
		{4, "A very long title that will wrap to multiple lines in a narrow column", "low"},
	}
	// Expected TUI order: #1 (critical), #2 (high), #3 (medium), #4 (low).

	for _, tt := range tasks {
		tk := &task.Task{
			ID:       tt.id,
			Title:    tt.title,
			Status:   statusTodo,
			Priority: tt.priority,
			Updated:  testRefTime,
		}
		path := filepath.Join(tasksDir, task.GenerateFilename(tt.id, tt.title))
		if err := task.Write(path, tk); err != nil {
			t.Fatalf("writing task: %v", err)
		}
	}

	const termHeight = 16
	b := tui.NewBoard(cfg)
	b.SetNow(testNow)
	b.Update(tea.WindowSizeMsg{Width: 100, Height: termHeight})

	// Navigate to "todo" column (col 1).
	b = sendKey(b, "l")

	// Expected sort order by ID (priority descending): 1, 2, 3, 4.
	expectedOrder := [4]int{1, 2, 3, 4}

	// Scroll down through all tasks, checking the selected task is visible.
	for i := 1; i < len(expectedOrder); i++ {
		b = sendKey(b, "j")
		v := b.View()
		selectedID := fmt.Sprintf("#%d", expectedOrder[i])
		if !containsStr(v, selectedID) {
			t.Errorf("after %d down-scrolls: selected task %s is not visible in the view",
				i, selectedID)
		}
	}

	// Also verify scrolling back up keeps the selected task visible.
	for i := len(expectedOrder) - 2; i >= 0; i-- {
		b = sendKey(b, "k")
		v := b.View()
		selectedID := fmt.Sprintf("#%d", expectedOrder[i])
		if !containsStr(v, selectedID) {
			t.Errorf("scrolling up to task %s: not visible in the view", selectedID)
		}
	}
}

func TestBoard_ErrorDoesNotHideColumnHeaders(t *testing.T) {
	// Bug #165: When an error is displayed, the status bar grows from 1 to 2
	// lines (error + status), but the board padding assumes a fixed chrome
	// height. This causes the total output to exceed the terminal height,
	// pushing the column header row off-screen.
	const termHeight = 40
	b, _ := setupTestBoard(t)
	b.Update(tea.WindowSizeMsg{Width: 120, Height: termHeight})

	// Navigate to "done" column (col 4) and trigger an error via moveNext.
	const doneCol = 4
	for range doneCol {
		b = sendKey(b, "l")
	}
	b = sendKey(b, "n") // moveNext on "done" → error: already at last status

	v := b.View()

	// The error should be visible.
	if !containsStr(v, "Error:") {
		t.Fatal("expected an error message in the view")
	}

	// Column headers must still be visible.
	for _, status := range []string{"backlog", "todo", "in-progress", "review", "done"} {
		if !containsStr(v, status) {
			t.Errorf("column header %q is not visible when error is displayed", status)
		}
	}

	// The total output must fit within the terminal height.
	lines := strings.Split(v, "\n")
	if len(lines) > termHeight {
		t.Errorf("view has %d lines, exceeds terminal height %d — header row is pushed off-screen",
			len(lines), termHeight)
	}
}

func TestBoard_ColumnHeadersAlwaysVisible(t *testing.T) {
	// Bug #174: Column headers can disappear at certain terminal sizes.
	// Test various heights with a board that has enough tasks to scroll.
	b, _ := setupTestBoard(t)

	statuses := []string{"backlog", "todo", "in-progress", "review", "done"}
	// Include small heights (5-7) where card+indicators can exceed budget.
	for _, height := range []int{5, 6, 7, 8, 10, 15, 20, 30, 40} {
		b.Update(tea.WindowSizeMsg{Width: 100, Height: height})
		v := b.View()

		// The first non-empty line should contain column headers.
		firstLine := strings.TrimSpace(stripANSI(strings.Split(v, "\n")[0]))
		if firstLine == "" {
			t.Errorf("height %d: first line is blank — headers are missing", height)
			continue
		}

		// Each status column header should be present.
		for _, status := range statuses {
			if !containsStr(v, status) {
				t.Errorf("height %d: column header %q is not visible", height, status)
			}
		}

		// View should never exceed terminal height.
		lines := strings.Split(v, "\n")
		if len(lines) > height {
			t.Errorf("height %d: view has %d lines, exceeds terminal height",
				height, len(lines))
		}
	}
}

func TestBoard_ColumnHeadersVisibleWithManyTasks(t *testing.T) {
	// Bug #174: With many tasks and constrained terminal height, column
	// headers can be pushed off-screen by card rendering that exceeds budget.
	dir := t.TempDir()
	kanbanDir := filepath.Join(dir, "kanban")
	tasksDir := filepath.Join(kanbanDir, "tasks")

	if err := os.MkdirAll(tasksDir, 0o750); err != nil {
		t.Fatalf("creating dirs: %v", err)
	}

	cfg := config.NewDefault("Header Test")
	const testTitleLines = 3
	cfg.TUI.TitleLines = testTitleLines
	cfg.SetDir(kanbanDir)
	if err := cfg.Save(); err != nil {
		t.Fatalf("saving config: %v", err)
	}

	// Create 35 tasks across columns with long titles that wrap to 3 lines.
	const taskCount = 35
	statuses := [5]string{"backlog", statusTodo, "in-progress", "review", "done"}
	for i := 1; i <= taskCount; i++ {
		status := statuses[i%len(statuses)]
		tk := &task.Task{
			ID:       i,
			Title:    fmt.Sprintf("Task %d with a longer title that might wrap across multiple lines", i),
			Status:   status,
			Priority: "medium",
			Updated:  testRefTime,
		}
		path := filepath.Join(tasksDir, task.GenerateFilename(i, tk.Title))
		if err := task.Write(path, tk); err != nil {
			t.Fatalf("writing task: %v", err)
		}
	}

	b := tui.NewBoard(cfg)
	b.SetNow(testNow)

	for _, height := range []int{10, 15, 20, 25, 30} {
		b.Update(tea.WindowSizeMsg{Width: 100, Height: height})
		v := b.View()
		lines := strings.Split(v, "\n")

		if len(lines) > height {
			t.Errorf("height %d: view has %d lines, exceeds terminal height — headers pushed off-screen",
				height, len(lines))
		}

		// Verify column headers are present in the first line.
		for _, status := range statuses {
			if !containsStr(lines[0], status) {
				t.Errorf("height %d: column header %q not in first line", height, status)
			}
		}
	}
}

func TestBoard_DebugScreenOpensAndCloses(t *testing.T) {
	b, _ := setupTestBoard(t)

	// Ctrl+D opens debug screen.
	b = sendSpecialKey(b, tea.KeyCtrlD)
	v := b.View()
	if !containsStr(v, "Debug Info") {
		t.Fatal("expected debug screen after Ctrl+D")
	}
	if !containsStr(v, "Terminal:") {
		t.Error("expected terminal size in debug screen")
	}

	// Esc closes debug screen.
	b = sendSpecialKey(b, tea.KeyEsc)
	v = b.View()
	if containsStr(v, "Debug Info") {
		t.Error("expected board view after closing debug screen")
	}
}

func TestBoard_DebugScreenShowsInfo(t *testing.T) {
	b, _ := setupTestBoard(t)

	b = sendSpecialKey(b, tea.KeyCtrlD)
	v := b.View()

	// Should show terminal dimensions.
	if !containsStr(v, "120x40") {
		t.Error("expected terminal size 120x40 in debug screen")
	}
	// Should show active column and row.
	if !containsStr(v, "Active col:") {
		t.Error("expected Active col in debug screen")
	}
	// Should show selected task info.
	if !containsStr(v, "Task A") {
		t.Error("expected selected task info in debug screen")
	}
}

func TestBoard_DebugScreenCtrlDCloses(t *testing.T) {
	b, _ := setupTestBoard(t)

	b = sendSpecialKey(b, tea.KeyCtrlD)
	if !containsStr(b.View(), "Debug Info") {
		t.Fatal("expected debug screen")
	}

	// Ctrl+D again should close it.
	b = sendSpecialKey(b, tea.KeyCtrlD)
	v := b.View()
	if containsStr(v, "Debug Info") {
		t.Error("expected board view after second Ctrl+D")
	}
}

func TestBoard_SortCycleUpdatesStatusBar(t *testing.T) {
	b, _ := setupTestBoard(t)

	// Default sort is priority, descending.
	if !containsStr(b.View(), "sort[priority↓]") {
		t.Fatalf("expected default sort priority↓ in status bar")
	}

	// 's' cycles priority -> created -> updated -> title -> priority.
	want := []string{"created", "updated", "title", "priority"}
	for _, field := range want {
		b = sendKey(b, "s")
		if !containsStr(b.View(), "sort["+field) {
			t.Errorf("expected sort field %q after pressing s, got:\n%s", field, b.View())
		}
	}
}

func TestBoard_SortReverseTogglesArrow(t *testing.T) {
	b, _ := setupTestBoard(t)

	// 'S' flips descending (↓) to ascending (↑).
	b = sendKey(b, "S")
	if !containsStr(b.View(), "sort[priority↑]") {
		t.Errorf("expected ascending arrow after S, got:\n%s", b.View())
	}

	b = sendKey(b, "S")
	if !containsStr(b.View(), "sort[priority↓]") {
		t.Errorf("expected descending arrow after second S, got:\n%s", b.View())
	}
}

func TestBoard_StartsSortedByConfiguredUpdatedDescending(t *testing.T) {
	b := setupTestBoardWithSort(t, "updated", nil)

	if !containsStr(b.View(), "sort[updated↓]") {
		t.Fatalf("expected start sort updated descending, got:\n%s", b.View())
	}
}

func TestBoard_StartsWithConfiguredSortReverseFalse(t *testing.T) {
	reverse := false
	b := setupTestBoardWithSort(t, "updated", &reverse)

	if !containsStr(b.View(), "sort[updated↑]") {
		t.Fatalf("expected start sort updated ascending, got:\n%s", b.View())
	}
}

func TestBoard_SetSortFieldChangesSortAndOrder(t *testing.T) {
	b, cfg := setupTestBoard(t)

	b.SetSortField("title")

	if cfg.TUI.SortField != "" {
		t.Errorf("SetSortField modified the config: tui.sort_field = %q, want unset", cfg.TUI.SortField)
	}
	v := b.View()
	if !containsStr(v, "sort[title↓]") {
		t.Fatalf("expected sort title descending after SetSortField, got:\n%s", v)
	}
	// backlog holds Task A and Task B; descending title puts Task B first.
	if posA, posB := indexOfStr(v, "Task A"), indexOfStr(v, "Task B"); posA < 0 || posB < 0 || posB > posA {
		t.Errorf("expected Task B before Task A under descending title sort")
	}
}

func TestBoard_SetSortFieldIgnoresUnknownField(t *testing.T) {
	b, _ := setupTestBoard(t)

	b.SetSortField("bogus")

	if !containsStr(b.View(), "sort[priority↓]") {
		t.Fatalf("expected sort to stay priority descending, got:\n%s", b.View())
	}
}

func TestBoard_SortByTitleOrdersTasks(t *testing.T) {
	b, _ := setupTestBoard(t)

	// Cycle to title sort (priority -> created -> updated -> title).
	for i := 0; i < 3; i++ {
		b = sendKey(b, "s")
	}

	// backlog holds Task A and Task B. The board defaults to reverse=true, so
	// title sort is descending: Task B sorts before Task A. This verifies the
	// title comparator is wired up.
	v := b.View()
	posA := indexOfStr(v, "Task A")
	posB := indexOfStr(v, "Task B")
	if posA < 0 || posB < 0 {
		t.Fatalf("expected both Task A and Task B visible")
	}
	if posB > posA {
		t.Errorf("expected Task B before Task A under descending title sort")
	}

	// Reversing to ascending flips the order to Task A before Task B.
	b = sendKey(b, "S")
	v = b.View()
	if indexOfStr(v, "Task A") > indexOfStr(v, "Task B") {
		t.Errorf("expected Task A before Task B under ascending title sort")
	}
}

func TestBoard_SearchFiltersByTitle(t *testing.T) {
	b, _ := setupTestBoard(t)

	b = sendKey(b, "/")
	b = sendKey(b, "b") // matches "Task B" only

	v := b.View()
	if !containsStr(v, "Task B") {
		t.Error("expected matching Task B to remain visible")
	}
	for _, gone := range []string{"Task A", "Task C", "Task D"} {
		if containsStr(v, gone) {
			t.Errorf("expected %q to be filtered out", gone)
		}
	}
	// While typing, the search input line is shown (not the status bar).
	if !containsStr(v, "esc:clear") {
		t.Error("expected search input line with esc:clear hint")
	}
}

func TestBoard_SearchEnterKeepsFilter(t *testing.T) {
	b, _ := setupTestBoard(t)

	b = sendKey(b, "/")
	b = sendKey(b, "b")
	b = sendSpecialKey(b, tea.KeyEnter)

	v := b.View()
	if containsStr(v, "Task A") {
		t.Error("expected filter to persist after Enter")
	}
	if !containsStr(v, "Task B") {
		t.Error("expected Task B to remain after Enter")
	}
	if !containsStr(v, `filter:"b"`) {
		t.Error("expected filter indicator after Enter")
	}
}

func TestBoard_SearchEscClearsFilter(t *testing.T) {
	b, _ := setupTestBoard(t)

	b = sendKey(b, "/")
	b = sendKey(b, "b")
	b = sendSpecialKey(b, tea.KeyEsc)

	v := b.View()
	for _, want := range []string{"Task A", "Task B", "Task C", "Task D"} {
		if !containsStr(v, want) {
			t.Errorf("expected %q visible after clearing filter", want)
		}
	}
	if containsStr(v, "filter:") {
		t.Error("expected no filter indicator after Esc")
	}
}

func TestBoard_SearchEmptyResultNoPanic(t *testing.T) {
	b, _ := setupTestBoard(t)

	b = sendKey(b, "/")
	for _, r := range "zzzzz" {
		b = sendKey(b, string(r))
	}

	v := b.View() // must not panic with all columns empty
	for _, gone := range []string{"Task A", "Task B", "Task C", "Task D"} {
		if containsStr(v, gone) {
			t.Errorf("expected %q filtered out", gone)
		}
	}

	// Navigating with an empty board must not panic either.
	b = sendKey(b, "j")
	b = sendKey(b, "l")
	_ = b.View()
}

// setupIDSearchBoard builds a board with IDs chosen to exercise ID-prefix vs
// exact ID search: #3 (Gamma), #12 (Alpha), #121 (Beta).
func setupIDSearchBoard(t *testing.T) *tui.Board {
	t.Helper()

	dir := t.TempDir()
	kanbanDir := filepath.Join(dir, "kanban")
	tasksDir := filepath.Join(kanbanDir, "tasks")
	if err := os.MkdirAll(tasksDir, 0o750); err != nil {
		t.Fatalf("creating dirs: %v", err)
	}

	cfg := config.NewDefault("ID Search Board")
	cfg.SetDir(kanbanDir)
	if err := cfg.Save(); err != nil {
		t.Fatalf("saving config: %v", err)
	}

	tasks := []struct {
		id    int
		title string
	}{
		{3, "Gamma"},
		{12, "Alpha"},
		{121, "Beta"},
	}
	for _, tt := range tasks {
		tk := &task.Task{ID: tt.id, Title: tt.title, Status: "backlog", Priority: "medium", Updated: testRefTime}
		path := filepath.Join(tasksDir, task.GenerateFilename(tt.id, tt.title))
		if err := task.Write(path, tk); err != nil {
			t.Fatalf("writing task: %v", err)
		}
	}

	b := tui.NewBoard(cfg)
	b.SetNow(testNow)
	b.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	return b
}

func typeSearch(b *tui.Board, query string) *tui.Board {
	b = sendKey(b, "/")
	for _, r := range query {
		b = sendKey(b, string(r))
	}
	return b
}

func TestBoard_SearchByIDPrefix(t *testing.T) {
	b := setupIDSearchBoard(t)

	// "#12" prefix-matches both #12 (Alpha) and #121 (Beta), excludes #3 (Gamma).
	b = typeSearch(b, "#12")
	v := b.View()
	if !containsStr(v, "Alpha") {
		t.Error("expected #12 Alpha to match prefix #12")
	}
	if !containsStr(v, "Beta") {
		t.Error("expected #121 Beta to match prefix #12")
	}
	if containsStr(v, "Gamma") {
		t.Error("expected #3 Gamma to be filtered out by prefix #12")
	}
}

func TestBoard_SearchByIDExactWithTrailingSpace(t *testing.T) {
	b := setupIDSearchBoard(t)

	// "#12 " (trailing space) requires an exact ID match: only #12 (Alpha).
	b = typeSearch(b, "#12 ")
	v := b.View()
	if !containsStr(v, "Alpha") {
		t.Error("expected #12 Alpha to match exact #12")
	}
	if containsStr(v, "Beta") {
		t.Error("expected #121 Beta to be excluded by exact #12 (trailing space)")
	}
	if containsStr(v, "Gamma") {
		t.Error("expected #3 Gamma to be excluded by exact #12")
	}
}

func TestBoard_SearchByIDBareHashShowsAll(t *testing.T) {
	b := setupIDSearchBoard(t)

	// A bare "#" with no digits yet does not filter anything out.
	b = typeSearch(b, "#")
	v := b.View()
	for _, want := range []string{"Alpha", "Beta", "Gamma"} {
		if !containsStr(v, want) {
			t.Errorf("expected %q visible for bare # query", want)
		}
	}
}

func TestBoard_SearchByIDTitleModeUnaffected(t *testing.T) {
	b := setupIDSearchBoard(t)

	// Without a leading #, the query stays a title substring match.
	b = typeSearch(b, "alph")
	v := b.View()
	if !containsStr(v, "Alpha") {
		t.Error("expected title search to match Alpha")
	}
	if containsStr(v, "Beta") || containsStr(v, "Gamma") {
		t.Error("expected only Alpha for title query 'alph'")
	}
}
