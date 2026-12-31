// Package tui implements an interactive terminal UI for kanban-md boards.
package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/textarea"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/glamour"
	glamourstyles "github.com/charmbracelet/glamour/styles"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/antopolskiy/kanban-md/internal/board"
	"github.com/antopolskiy/kanban-md/internal/config"
	"github.com/antopolskiy/kanban-md/internal/filelock"
	"github.com/antopolskiy/kanban-md/internal/task"
)

// view represents the current screen state.
type view int

const (
	viewBoard view = iota
	viewDetail
	viewMove
	viewConfirmDelete
	viewHelp
	viewCreate
	viewDebug
	viewSearch
)

// sortFields is the ordered set of fields the board sort key cycles through.
var sortFields = []string{"priority", "created", "updated", "title"}

// Key and layout constants.
const (
	keyEsc      = "esc"
	keyLeft     = "left"
	keyRight    = "right"
	keyDown     = "down"
	keyUp       = "up"
	keyEnter    = "enter"
	keyTab      = "tab"
	keyShiftTab = "shift+tab"
	keyHome     = "home"
	keyEnd      = "end"
	keyCtrlV    = "ctrl+v"
	keyCtrlO    = "ctrl+o"

	tagMaxFraction = 2 // tags get at most 1/N of card width
	boardChrome    = 2 // blank line + status bar below the column area
	errorChrome    = 1 // extra line when error toast is displayed
	maxScrollOff   = 1<<31 - 1
	// noLineLimit is a sentinel passed to wrapTitle to allow unlimited lines.
	noLineLimit          = 1<<31 - 1
	tickInterval         = 30 * time.Second // how often durations refresh
	createInputOverhead  = 6                // dialogPadX*2 + border(2)
	createBodyInputLines = 6                // fixed visible lines in create textarea

	// Create wizard steps.
	stepTitle    = 0
	stepBody     = 1
	stepPriority = 2
	stepTags     = 3
	stepCount    = 4
)

// Board is the top-level bubbletea model.
type Board struct {
	cfg             *config.Config
	allTasks        []*task.Task // includes archived tasks for explicit relationship context
	tasks           []*task.Task
	unfilteredTasks []*task.Task // active tasks before the board search filter is applied
	columns         []column
	activeCol       int
	activeRow       int
	view            view
	width           int
	height          int
	err             error
	// hideEmptyColumns controls whether status columns with zero visible tasks
	// are removed from the board view.
	hideEmptyColumns bool
	// narrowThreshold is the width below which the board renders a single
	// column at a time (<= 0 = automatic); forceNarrow is the --narrow flag.
	narrowThreshold  int
	forceNarrow      bool
	now              func() time.Time // clock for duration display; defaults to time.Now
	mouseEnabled     bool
	mouseNow         func() time.Time
	layoutGeneration uint64
	layout           layoutSnapshot
	pointer          pointerState

	// Sort state.
	sortField   string // one of sortFields
	sortReverse bool   // true = descending order

	// Search/filter.
	filterQuery string          // active title/tag or ID filter; empty = no filter
	searchInput textinput.Model // input shown while typing the query
	searchReady bool
	hierarchy   *taskHierarchy
	hasLevels   bool // an active task is not a root, so level cues carry information
	activeByID  map[int]*task.Task
	depthFilter *int // nil = all, unknownDepth = cyclic ancestry

	// Detail view.
	detailTask      *task.Task
	detailScrollOff int
	detailFocusID   int
	detailHistory   []detailFrame
	detailOriginID  int

	// Move view.
	moveStatuses []string
	moveCursor   int

	// Delete confirmation.
	deleteID    int
	deleteTitle string

	// Create wizard.
	createStatus      string // column where task will be created
	createStep        int    // current wizard step (0=title, 1=body, 2=priority, 3=tags)
	createPriority    int    // index into cfg.Priorities
	createIsEdit      bool
	createEditID      int
	createInputsReady bool
	createTitleInput  textinput.Model
	createBodyInput   textarea.Model
	createTagsInput   textinput.Model

	// Clipboard operations are fenced to the input that initiated them.
	paste          pasteState
	clipboardRead  clipboardReader
	imagePrompt    bool
	imagePathInput textinput.Model
	imageNotice    string
}

// column groups tasks belonging to a single status.
type column struct {
	status    string
	tasks     []*task.Task
	scrollOff int // first visible row index
}

// NewBoard creates a new Board model from a config.
func NewBoard(cfg *config.Config) *Board {
	b := &Board{
		cfg:              cfg,
		now:              time.Now,
		mouseNow:         time.Now,
		hideEmptyColumns: cfg.TUI.HideEmptyColumns,
		sortField:        "priority",
		sortReverse:      true,
	}
	b.loadTasks()
	return b
}

// SetNow overrides the clock function used for duration display (for testing).
func (b *Board) SetNow(fn func() time.Time) {
	b.now = fn
}

// SetMouseEnabled controls whether the board responds to mouse messages and
// renders mouse-specific affordances. Bubble Tea mouse reporting must also be
// enabled by the caller.
func (b *Board) SetMouseEnabled(v bool) {
	b.mouseEnabled = v
	b.invalidatePointerState()
}

// SetMouseNow overrides the clock used for double-click detection.
func (b *Board) SetMouseNow(fn func() time.Time) {
	b.mouseNow = fn
}

// SetHideEmptyColumns controls whether empty status columns are shown.
func (b *Board) SetHideEmptyColumns(v bool) {
	b.hideEmptyColumns = v
	b.invalidatePointerState()
	b.reloadKeepingSelection()
}

// SetNarrowThreshold sets the terminal width below which the board renders in
// narrow (single-column) mode. Values <= 0 fall back to the default.
func (b *Board) SetNarrowThreshold(v int) {
	b.narrowThreshold = v
}

// SetForceNarrow forces narrow (single-column) rendering at any width.
func (b *Board) SetForceNarrow(v bool) {
	b.forceNarrow = v
}

// minUsableColumnWidth is the narrowest a column can get before the
// multi-column board stops being readable.
const minUsableColumnWidth = 14

// narrow reports whether the board should render in single-column mode:
// when the terminal cannot give every visible column a usable width, or the
// configured threshold says so.
func (b *Board) narrow() bool {
	if b.forceNarrow {
		return true
	}
	if b.width <= 0 || len(b.columns) == 0 {
		return false
	}
	threshold := b.narrowThreshold
	if threshold <= 0 {
		threshold = minUsableColumnWidth * len(b.columns)
	}
	return b.width < threshold
}

// Init implements tea.Model.
func (b *Board) Init() tea.Cmd {
	return tickCmd()
}

// Update implements tea.Model.
func (b *Board) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyMsg:
		b.err = nil
		b.invalidatePointerState()
		return b.handleKey(msg)
	case tea.MouseMsg:
		b.err = nil
		return b.handleMouse(tea.MouseEvent(msg))
	case tea.WindowSizeMsg:
		b.invalidatePointerState()
		b.width = msg.Width
		b.height = msg.Height
		b.applyCreateInputLayout()
		return b, nil
	case ReloadMsg:
		b.invalidatePointerState()
		b.reloadKeepingSelection()
		b.refreshDetailTask()
		return b, nil
	case TickMsg:
		return b, tickCmd()
	case errMsg:
		b.invalidatePointerState()
		b.err = msg.err
		return b, nil
	case pasteFinishedMsg:
		return b.finishPaste(msg)
	case externalEditorFinishedMsg:
		b.invalidatePointerState()
		b.loadTasks()
		b.selectTaskByID(msg.taskID)
		if msg.err != nil {
			b.err = fmt.Errorf("external editor: %w", msg.err)
		}
		return b, nil
	}
	return b, nil
}

// View implements tea.Model.
func (b *Board) View() string {
	if b.width == 0 {
		return "Loading..."
	}

	b.layout = layoutSnapshot{
		generation: b.layoutGeneration,
		width:      b.width,
		height:     b.height,
		view:       b.view,
	}

	switch b.view {
	case viewDetail:
		return b.viewDetail()
	case viewMove:
		return b.viewMoveDialog()
	case viewConfirmDelete:
		return b.viewDeleteConfirm()
	case viewHelp:
		return b.viewHelp()
	case viewCreate:
		return b.viewCreateDialog()
	case viewDebug:
		return b.viewDebugScreen()
	case viewSearch:
		return b.viewBoard()
	default:
		return b.viewBoard()
	}
}

func (b *Board) handleKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	// Global keys.
	if key.Matches(msg, key.NewBinding(key.WithKeys("ctrl+c"))) {
		b.cancelPaste()
		return b, tea.Quit
	}
	if b.paste.pending {
		if msg.Type != tea.KeyEscape {
			return b, nil
		}
		b.cancelPaste()
		b.imageNotice = ""
	}

	switch b.view {
	case viewBoard:
		return b.handleBoardKey(msg)
	case viewDetail:
		return b.handleDetailKey(msg)
	case viewMove:
		return b.handleMoveKey(msg)
	case viewConfirmDelete:
		return b.handleDeleteKey(msg)
	case viewHelp:
		return b.handleHelpKey(msg)
	case viewCreate:
		return b.handleCreateKey(msg)
	case viewDebug:
		return b.handleDebugKey(msg)
	case viewSearch:
		return b.handleSearchKey(msg)
	}

	return b, nil
}

func (b *Board) handleBoardKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "q", keyEsc:
		return b, tea.Quit
	case "?":
		b.view = viewHelp
	case "h", keyLeft, "l", keyRight, "j", keyDown, "k", keyUp:
		b.handleNavigation(msg.String())
	case keyTab:
		b.handleNavigation("l")
	case "shift+tab":
		b.handleNavigation("h")
	case keyEnter:
		b.handleEnter()
	case "n":
		return b.moveNext()
	case "p":
		return b.movePrev()
	case "+", "=":
		return b.raisePriority()
	case "-", "_":
		return b.lowerPriority()
	default:
		return b.handleBoardActionKey(msg)
	}
	return b, nil
}

// handleBoardActionKey handles the less-frequent board action keys (create,
// edit, move, delete, refresh, sort, search, debug). Split out from
// handleBoardKey to keep each dispatch's cyclomatic complexity manageable.
func (b *Board) handleBoardActionKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "m":
		b.handleMoveStart()
	case "c":
		b.handleCreateStart()
	case "e":
		b.handleEditStart()
	case "E":
		return b.openSelectedTaskInExternalEditor()
	case "d":
		b.handleDeleteStart()
	case "r":
		b.reloadKeepingSelection()
	case "s":
		b.cycleSortField()
	case "S":
		b.sortReverse = !b.sortReverse
		b.reloadKeepingSelection()
	case "v":
		b.cycleDepth()
	case "/":
		b.handleSearchStart()
	case "ctrl+d":
		b.view = viewDebug
	}
	return b, nil
}

// cycleSortField advances the sort field to the next entry in sortFields
// (wrapping around) and reloads, keeping the cursor on the same task.
func (b *Board) cycleSortField() {
	idx := 0
	for i, f := range sortFields {
		if f == b.sortField {
			idx = i
			break
		}
	}
	b.sortField = sortFields[(idx+1)%len(sortFields)]
	b.reloadKeepingSelection()
}

// reloadKeepingSelection reloads tasks (re-applying sort/filter) and keeps the
// cursor on the previously selected task when it is still visible.
func (b *Board) reloadKeepingSelection() {
	var selectedID int
	if t := b.selectedTask(); t != nil {
		selectedID = t.ID
	}
	b.loadTasks()
	if selectedID == 0 {
		return
	}
	b.selectTaskByID(selectedID)
}

// handleSearchStart enters the live search input mode, seeding the input
// with any currently active filter.
func (b *Board) handleSearchStart() {
	b.cancelPaste()
	if !b.searchReady {
		b.searchInput = textinput.New()
		b.searchInput.Prompt = "/"
		b.searchReady = true
	}
	b.searchInput.SetValue(b.filterQuery)
	b.searchInput.SetCursor(len([]rune(b.filterQuery)))
	b.searchInput.Focus()
	b.view = viewSearch
}

// handleSearchKey handles keypresses while the search input is focused. Esc
// clears the filter, Enter keeps it, any other key updates the live filter.
func (b *Board) handleSearchKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case keyCtrlV:
		return b, b.pasteClipboard(false)
	case keyEsc:
		b.searchInput.Blur()
		b.filterQuery = ""
		b.view = viewBoard
		b.reloadKeepingSelection()
		return b, nil
	case keyEnter:
		b.searchInput.Blur()
		b.view = viewBoard
		return b, nil
	}

	m, cmd := b.searchInput.Update(msg)
	b.searchInput = m
	// Store the raw value (not trimmed) so a trailing space in ID search mode
	// remains significant; matchesFilter handles trimming/case per mode.
	b.filterQuery = b.searchInput.Value()
	b.reloadKeepingSelection()
	return b, cmd
}

// matchesFilter reports whether task t matches the active search query.
//
// A query starting with "#" searches ticket IDs: while typing, the digits
// prefix-match the ID ("#12" matches #12, #121, ...), and a trailing space
// ("#12 ") requires an exact ID match (only #12). A bare "#" (no digits yet)
// matches everything. Any other query is a case-insensitive substring match
// on the title or any individual tag.
func matchesFilter(t *task.Task, query string) bool {
	if strings.HasPrefix(query, "#") {
		rest := query[1:]
		exact := strings.HasSuffix(rest, " ")
		digits := strings.TrimSpace(rest)
		if digits == "" {
			return true
		}
		id := strconv.Itoa(t.ID)
		if exact {
			return id == digits
		}
		return strings.HasPrefix(id, digits)
	}

	needle := strings.TrimSpace(strings.ToLower(query))
	if needle == "" {
		return true
	}
	if strings.Contains(strings.ToLower(t.Title), needle) {
		return true
	}
	for _, tag := range t.Tags {
		if strings.Contains(strings.ToLower(tag), needle) {
			return true
		}
	}
	return false
}

func (b *Board) handleNavigation(k string) {
	switch k {
	case "h", keyLeft:
		if b.activeCol > 0 {
			b.activeCol--
			b.clampRow()
		}
	case "l", keyRight:
		if b.activeCol < len(b.columns)-1 {
			b.activeCol++
			b.clampRow()
		}
	case "j", keyDown:
		col := b.currentColumn()
		if col != nil && b.activeRow < len(col.tasks)-1 {
			b.activeRow++
			b.ensureVisible()
		}
	case "k", keyUp:
		if b.activeRow > 0 {
			b.activeRow--
			b.ensureVisible()
		}
	}
}

func (b *Board) handleEnter() {
	if t := b.selectedTask(); t != nil {
		b.detailTask = t
		b.detailScrollOff = 0
		b.detailFocusID = 0
		b.detailHistory = nil
		b.detailOriginID = t.ID
		b.view = viewDetail
		b.invalidatePointerState()
	}
}

func (b *Board) handleMoveStart() {
	if t := b.selectedTask(); t != nil {
		b.moveStatuses = b.cfg.StatusNames()
		b.moveCursor = b.cfg.StatusIndex(t.Status)
		if b.moveCursor < 0 {
			b.moveCursor = 0
		}
		b.view = viewMove
	}
}

func (b *Board) handleDeleteStart() {
	if t := b.selectedTask(); t != nil {
		b.deleteID = t.ID
		b.deleteTitle = t.Title
		b.view = viewConfirmDelete
	}
}

func (b *Board) handleCreateStart() {
	col := b.currentColumn()
	if col == nil {
		return
	}
	b.initCreateInputs()
	b.createIsEdit = false
	b.createEditID = 0
	b.createStatus = col.status
	b.createStep = stepTitle
	b.createPriority = b.defaultPriorityIndex()
	b.createTitleInput.SetValue("")
	b.createBodyInput.SetValue("")
	b.createTagsInput.SetValue("")
	b.view = viewCreate
	b.focusCreateField()
}

func (b *Board) handleEditStart() {
	b.startEdit(b.selectedTask())
}

// startEdit opens the edit wizard for t, from either the board or its details.
func (b *Board) startEdit(t *task.Task) {
	if t == nil {
		return
	}

	b.initCreateInputs()
	b.createIsEdit = true
	b.createEditID = t.ID
	b.createStatus = t.Status
	b.createStep = stepTitle
	b.createPriority = b.cfg.PriorityIndex(t.Priority)
	if b.createPriority < 0 {
		b.createPriority = b.defaultPriorityIndex()
	}
	bodyText := strings.TrimSuffix(t.Body, "\n")
	tagText := strings.Join(t.Tags, ",")
	b.createTitleInput.SetValue(t.Title)
	b.createBodyInput.SetValue(bodyText)
	b.createTagsInput.SetValue(tagText)
	b.createTitleInput.SetCursor(len([]rune(t.Title)))
	b.createBodyInput.SetCursor(len([]rune(bodyText)))
	b.createTagsInput.SetCursor(len([]rune(tagText)))
	b.focusCreateField()
	b.view = viewCreate
}

func (b *Board) defaultPriorityIndex() int {
	for i, p := range b.cfg.Priorities {
		if p == b.cfg.Defaults.Priority {
			return i
		}
	}
	return 0
}

func (b *Board) resetCreateState() {
	b.cancelPaste()
	b.imagePrompt = false
	b.imageNotice = ""
	b.createIsEdit = false
	b.createEditID = 0
	b.createTitleInput.SetValue("")
	b.createBodyInput.SetValue("")
	b.createTagsInput.SetValue("")
	b.createTitleInput.Blur()
	b.createBodyInput.Blur()
	b.createTagsInput.Blur()
}

// closeCreateWizard discards the wizard state and returns to the view it was
// opened from: the task details when editing from there, otherwise the board.
func (b *Board) closeCreateWizard() {
	b.resetCreateState()
	b.view = viewBoard
	if b.detailTask != nil {
		b.view = viewDetail
		// The task may have changed or disappeared while the wizard was open.
		b.refreshDetailTask()
	}
}

func (b *Board) handleCreateKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if b.imagePrompt {
		return b.handleImagePromptKey(msg)
	}
	if cmd, handled := b.handleCreateAttachmentKey(msg); handled {
		return b, cmd
	}
	// Esc always cancels the entire wizard.
	if msg.Type == tea.KeyEscape {
		b.closeCreateWizard()
		return b, nil
	}

	// Enter always submits the wizard (from any step).
	if msg.Type == tea.KeyEnter {
		if b.createIsEdit {
			return b.executeEdit()
		}
		return b.executeCreate()
	}

	// Tab advances to next step.
	if msg.String() == "tab" {
		if b.createStep < stepCount-1 {
			b.createStep++
		}
		b.focusCreateField()
		return b, nil
	}

	// Shift+Tab goes back to previous step.
	if msg.String() == keyShiftTab {
		if b.createStep > 0 {
			b.createStep--
		}
		b.focusCreateField()
		return b, nil
	}

	switch b.createStep {
	case stepTitle:
		return b.handleCreateTitle(msg)
	case stepBody:
		return b.handleCreateBody(msg)
	case stepPriority:
		return b.handleCreatePriority(msg)
	case stepTags:
		return b.handleCreateTags(msg)
	}
	return b, nil
}

func (b *Board) handleCreateTitle(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	cmd := b.applyCreateTextInput(msg, &b.createTitleInput)
	if cmd != nil {
		return b, cmd
	}
	return b, nil
}

func (b *Board) handleCreateBody(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	m, cmd := b.createBodyInput.Update(msg)
	b.createBodyInput = m
	return b, cmd
}

func (b *Board) handleCreatePriority(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "j", keyDown:
		if b.createPriority < len(b.cfg.Priorities)-1 {
			b.createPriority++
		}
	case "k", keyUp:
		if b.createPriority > 0 {
			b.createPriority--
		}
	}
	return b, nil
}

func (b *Board) handleCreateTags(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	cmd := b.applyCreateTextInput(msg, &b.createTagsInput)
	if cmd != nil {
		return b, cmd
	}
	return b, nil
}

func (b *Board) initCreateInputs() {
	b.cancelPaste()
	b.imagePrompt = false
	b.imageNotice = ""
	b.createTitleInput = textinput.New()
	b.createTitleInput.Prompt = ""
	b.createTagsInput = textinput.New()
	b.createTagsInput.Prompt = ""

	b.createBodyInput = textarea.New()
	b.createBodyInput.Prompt = ""
	b.createBodyInput.ShowLineNumbers = false
	b.createBodyInput.SetHeight(createBodyInputLines)
	b.createInputsReady = true

	b.applyCreateInputLayout()
}

func (b *Board) applyCreateTextInput(msg tea.KeyMsg, input *textinput.Model) tea.Cmd {
	m, cmd := input.Update(msg)
	*input = m
	return cmd
}

func (b *Board) focusCreateField() {
	if !b.createInputsReady {
		return
	}

	b.createTitleInput.Blur()
	b.createBodyInput.Blur()
	b.createTagsInput.Blur()

	switch b.createStep {
	case stepTitle:
		b.createTitleInput.Focus()
	case stepBody:
		b.createBodyInput.Focus()
	case stepTags:
		b.createTagsInput.Focus()
	}
}

func (b *Board) applyCreateInputLayout() {
	if !b.createInputsReady {
		return
	}

	inputWidth := b.createInputWidth("Title: ")
	if inputWidth <= 0 {
		return
	}

	b.createTitleInput.Width = inputWidth
	b.createTagsInput.Width = inputWidth
	b.createBodyInput.SetWidth(inputWidth)
	b.createBodyInput.SetHeight(createBodyInputLines)
}

func (b *Board) executeCreate() (tea.Model, tea.Cmd) {
	title := strings.TrimSpace(b.createTitleInput.Value())
	if title == "" {
		b.closeCreateWizard()
		return b, nil
	}

	body := strings.TrimSpace(b.createBodyInput.Value())
	priority := b.selectedCreatePriority()
	tags := parseTagsCSV(b.createTagsInput.Value())

	// Acquire exclusive lock to prevent concurrent creates from
	// reading the same next_id and generating duplicate task IDs.
	unlock, err := filelock.Lock(filepath.Join(b.cfg.Dir(), ".lock"))
	if err != nil {
		b.err = fmt.Errorf("acquiring lock: %w", err)
		return b, nil
	}
	defer unlock() //nolint:errcheck // best-effort unlock

	// Reload config from disk to get the current NextID, since another
	// process may have created tasks while the TUI was running.
	freshCfg, err := config.Load(b.cfg.Dir())
	if err != nil {
		b.err = fmt.Errorf("reloading config: %w", err)
		return b, nil
	}
	b.cfg.NextID = freshCfg.NextID

	params := board.CreateParams{
		Title:    title,
		Status:   b.createStatus,
		Priority: priority,
		Tags:     tags,
		Body:     body,
	}

	result, createErr := board.Create(b.cfg, params, b.now())
	if createErr != nil {
		if b.cfg.NextID != freshCfg.NextID {
			// The task was written before saving the ID counter failed. Show
			// that task instead of offering another create with its stale ID.
			b.resetCreateState()
			b.view = viewBoard
			b.loadTasks()
			b.selectTaskByID(freshCfg.NextID)
		}
		b.err = fmt.Errorf("creating task: %w", createErr)
		return b, nil
	}

	b.resetCreateState()
	b.view = viewBoard
	b.loadTasks()
	b.selectTaskByID(result.Task.ID)
	return b, nil
}

func (b *Board) executeEdit() (tea.Model, tea.Cmd) {
	title := strings.TrimSpace(b.createTitleInput.Value())
	if title == "" {
		b.closeCreateWizard()
		return b, nil
	}

	body := strings.TrimSpace(b.createBodyInput.Value())
	priority := b.selectedCreatePriority()
	tags := parseTagsCSV(b.createTagsInput.Value())
	editID := b.createEditID

	_, editErr := board.Edit(b.cfg, editID, tuiClaimant(), false,
		func(t *task.Task) (bool, error) {
			t.Title = title
			t.Body = body
			t.Priority = priority
			t.Tags = tags
			return true, nil // TUI edit always has changes (user confirmed)
		}, b.now())
	if editErr != nil {
		b.err = fmt.Errorf("editing task #%d: %w", editID, editErr)
		return b, nil
	}

	b.loadTasks()
	b.selectTaskByID(editID)
	b.closeCreateWizard()
	return b, nil
}

func (b *Board) selectedCreatePriority() string {
	priority := b.cfg.Defaults.Priority
	if b.createPriority >= 0 && b.createPriority < len(b.cfg.Priorities) {
		priority = b.cfg.Priorities[b.createPriority]
	}
	return priority
}

// tuiClaimant returns a claimant identifier for TUI operations.
// Uses the hostname to auto-claim tasks when require_claim is set,
// since the TUI is for interactive human use (not multi-agent coordination).
func tuiClaimant() string {
	host, err := os.Hostname()
	if err != nil || host == "" {
		return "tui"
	}
	return "tui@" + host
}

func parseTagsCSV(raw string) []string {
	var tags []string
	for _, tag := range strings.Split(raw, ",") {
		tag = strings.TrimSpace(tag)
		if tag != "" {
			tags = append(tags, tag)
		}
	}
	return tags
}

func (b *Board) selectTaskByID(id int) {
	for colIdx := range b.columns {
		for rowIdx, t := range b.columns[colIdx].tasks {
			if t.ID == id {
				b.activeCol = colIdx
				b.activeRow = rowIdx
				b.ensureVisible()
				return
			}
		}
	}
	b.clampRow()
}

func (b *Board) handleDetailKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "q":
		b.closeDetail()
	case keyEsc, "backspace":
		b.backDetail()
	case keyTab:
		b.focusRelation(false)
	case keyShiftTab:
		b.focusRelation(true)
	case keyEnter:
		b.openRelation(b.detailFocusID)
	case "e":
		b.startEdit(b.detailTask)
	case "j", keyDown:
		b.detailScrollOff++
	case "k", keyUp:
		if b.detailScrollOff > 0 {
			b.detailScrollOff--
		}
	case "g":
		b.detailScrollOff = 0
	case "G":
		// Set to large value; viewDetail will clamp it.
		b.detailScrollOff = maxScrollOff
	}
	return b, nil
}

func (b *Board) handleMoveKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case keyEsc, "q":
		b.view = viewBoard
	case "j", keyDown:
		if b.moveCursor < len(b.moveStatuses)-1 {
			b.moveCursor++
		}
	case "k", keyUp:
		if b.moveCursor > 0 {
			b.moveCursor--
		}
	case keyEnter:
		return b.executeMove(b.moveStatuses[b.moveCursor])
	}
	return b, nil
}

func (b *Board) handleDeleteKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "y", "Y":
		return b.executeDelete()
	case "n", "N", keyEsc, "q":
		b.view = viewBoard
	}
	return b, nil
}

func (b *Board) handleHelpKey(_ tea.KeyMsg) (tea.Model, tea.Cmd) {
	b.view = viewBoard
	return b, nil
}

func (b *Board) handleDebugKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case keyEsc, "q", "ctrl+d":
		b.view = viewBoard
	}
	return b, nil
}

// loadTasks reads all tasks and organizes them into columns.
func (b *Board) loadTasks() {
	var selectedStatus string
	scrollOffsets := make(map[string]int, len(b.columns))
	if col := b.currentColumn(); col != nil {
		selectedStatus = col.status
	}
	for _, col := range b.columns {
		scrollOffsets[col.status] = col.scrollOff
	}
	tasks, _, err := task.ReadAllLenient(b.cfg.TasksPath())
	if err != nil {
		b.err = err
		return
	}
	b.err = nil
	visibleTasks := b.replaceTaskCollections(tasks)

	// Sort tasks by the active sort key.
	board.Sort(visibleTasks, b.sortField, b.sortReverse, b.cfg)

	// Build columns from board statuses (excludes archived).
	displayStatuses := b.cfg.BoardStatuses()
	if b.hideEmptyColumns {
		counts := make(map[string]int, len(displayStatuses))
		for _, t := range visibleTasks {
			counts[t.Status]++
		}

		filtered := make([]string, 0, len(displayStatuses))
		for _, status := range displayStatuses {
			if counts[status] > 0 {
				filtered = append(filtered, status)
			}
		}

		// Keep all columns when the board has no visible tasks so empty boards
		// still render and allow creating new tasks.
		if len(filtered) > 0 {
			displayStatuses = filtered
		}
	}

	b.columns = make([]column, len(displayStatuses))
	for i, status := range displayStatuses {
		b.columns[i] = column{status: status, scrollOff: scrollOffsets[status]}
		if status == selectedStatus {
			b.activeCol = i
		}
	}

	for _, t := range visibleTasks {
		for i := range b.columns {
			if b.columns[i].status == t.Status {
				b.columns[i].tasks = append(b.columns[i].tasks, t)
				break
			}
		}
	}
	for i := range b.columns {
		col := &b.columns[i]
		col.scrollOff = max(0, min(col.scrollOff, len(col.tasks)-1))
	}

	b.clampRow()
}

// replaceTaskCollections keeps hierarchy and relation availability independent
// of the search/depth predicate used for visible cards.
func (b *Board) replaceTaskCollections(tasks []*task.Task) []*task.Task {
	b.allTasks = tasks
	b.hierarchy = newTaskHierarchy(tasks)
	b.activeByID = make(map[int]*task.Task)
	b.hasLevels = false
	var activeTasks []*task.Task
	for _, t := range tasks {
		if !b.cfg.IsArchivedStatus(t.Status) {
			activeTasks = append(activeTasks, t)
			b.activeByID[t.ID] = t
			b.hasLevels = b.hasLevels || b.hierarchy.depths[t.ID] != 0
		}
	}
	b.unfilteredTasks = activeTasks
	b.reconcileDepthFilter()
	var visibleTasks []*task.Task
	for _, t := range activeTasks {
		if matchesFilter(t, b.filterQuery) && (b.depthFilter == nil || b.hierarchy.depths[t.ID] == *b.depthFilter) {
			visibleTasks = append(visibleTasks, t)
		}
	}
	b.tasks = visibleTasks
	return visibleTasks
}

// refreshDetailTask updates the detail view task pointer after a reload.
// If the task was deleted or moved to an archived status, it closes the detail view.
func (b *Board) refreshDetailTask() {
	if b.view != viewDetail || b.detailTask == nil {
		return
	}
	id := b.detailTask.ID
	for _, t := range b.unfilteredTasks {
		if t.ID == id {
			b.detailTask = t
			b.refreshDetailFocus()
			return
		}
	}
	// Task no longer visible (deleted or archived) — close detail view.
	b.closeDetail()
}

func (b *Board) currentColumn() *column {
	if b.activeCol >= 0 && b.activeCol < len(b.columns) {
		return &b.columns[b.activeCol]
	}
	return nil
}

func (b *Board) selectedTask() *task.Task {
	col := b.currentColumn()
	if col == nil || len(col.tasks) == 0 {
		return nil
	}
	if b.activeRow >= 0 && b.activeRow < len(col.tasks) {
		return col.tasks[b.activeRow]
	}
	return nil
}

func (b *Board) clampRow() {
	if len(b.columns) == 0 {
		b.activeCol = 0
		b.activeRow = 0
		return
	}
	if b.activeCol < 0 {
		b.activeCol = 0
	}
	if b.activeCol >= len(b.columns) {
		b.activeCol = len(b.columns) - 1
	}

	col := b.currentColumn()
	if col == nil || len(col.tasks) == 0 {
		b.activeRow = 0
		return
	}
	if b.activeRow >= len(col.tasks) {
		b.activeRow = len(col.tasks) - 1
	}
	b.ensureVisible()
}

// chromeHeight returns the number of lines consumed by non-card elements below
// the column area: blank line + status bar (+ error line when an error is shown).
func (b *Board) chromeHeight() int {
	h := boardChrome
	if b.err != nil {
		h += errorChrome
	}
	return h
}

// visibleCardsForColumn returns the number of cards that fit in the column,
// accounting for scroll indicator lines ("↑ N more" / "↓ N more") that
// consume vertical space.
func (b *Board) visibleCardsForColumn(col *column, width int) int {
	budget := b.height - b.chromeHeight()
	if budget < 1 {
		return 1
	}

	// Always need 1 line for column header.
	avail := budget - 1
	// Narrow mode adds a one-line tab strip above the column.
	if b.narrow() {
		avail--
	}

	// Check if up indicator is needed.
	if col.scrollOff > 0 {
		avail--
	}

	// Compute cards assuming no down indicator.
	n := b.fitCardsInHeight(col, avail, width)

	// Check if down indicator is needed.
	if col.scrollOff+n < len(col.tasks) {
		// Re-compute with 1 fewer line for the down indicator.
		n = b.fitCardsInHeight(col, avail-1, width)
		if n < 1 {
			n = 1
		}
	}

	return n
}

// ensureVisible adjusts the active column's scroll offset so the
// selected row is within the visible window.
//
// Because visibleCardsForColumn depends on scrollOff (different cards at
// different offsets have different heights, and the up-indicator presence
// changes available space), a single adjustment may not be enough: the
// new scrollOff may yield a different maxVis that still excludes the
// selected row. We iterate until the position stabilizes.
func (b *Board) ensureVisible() {
	col := b.currentColumn()
	if col == nil {
		return
	}
	// Use the width the active column actually renders at — full terminal
	// width in narrow mode — or scroll math disagrees with the render.
	w := b.columnWidth()
	if b.narrow() {
		w = b.width
	}

	for range len(col.tasks) + 1 {
		maxVis := b.visibleCardsForColumn(col, w)

		switch {
		case b.activeRow >= col.scrollOff+maxVis:
			// Scroll down: selected row is below visible window.
			col.scrollOff = b.activeRow - maxVis + 1
		case b.activeRow < col.scrollOff:
			// Scroll up: selected row is above visible window.
			col.scrollOff = b.activeRow
		default:
			return // selected row is visible
		}
	}
}

func (b *Board) fitCardsInHeight(col *column, avail, width int) int {
	if len(col.tasks) == 0 {
		return 1
	}
	if avail < 1 {
		return 1
	}

	used := 0
	count := 0
	for i := col.scrollOff; i < len(col.tasks); i++ {
		cardLines := b.cardHeight(col.tasks[i], width)
		if count > 0 && used+cardLines > avail {
			break
		}
		count++
		used += cardLines
		if used >= avail {
			break
		}
	}

	if count < 1 {
		return 1
	}
	return count
}

// moveNext moves the selected task to the next board status (excludes archived).
func (b *Board) moveNext() (tea.Model, tea.Cmd) {
	t := b.selectedTask()
	if t == nil {
		return b, nil
	}

	boardStatuses := b.cfg.BoardStatuses()
	idx := indexOf(boardStatuses, t.Status)
	if idx < 0 || idx >= len(boardStatuses)-1 {
		b.err = fmt.Errorf("task #%d is already at the last status", t.ID)
		return b, nil
	}

	return b.executeMove(boardStatuses[idx+1])
}

// movePrev moves the selected task to the previous board status (excludes archived).
func (b *Board) movePrev() (tea.Model, tea.Cmd) {
	t := b.selectedTask()
	if t == nil {
		return b, nil
	}

	boardStatuses := b.cfg.BoardStatuses()
	idx := indexOf(boardStatuses, t.Status)
	if idx <= 0 {
		b.err = fmt.Errorf("task #%d is already at the first status", t.ID)
		return b, nil
	}

	return b.executeMove(boardStatuses[idx-1])
}

// raisePriority increases the selected task's priority by one level.
func (b *Board) raisePriority() (tea.Model, tea.Cmd) {
	t := b.selectedTask()
	if t == nil {
		return b, nil
	}

	idx := b.cfg.PriorityIndex(t.Priority)
	if idx < 0 || idx >= len(b.cfg.Priorities)-1 {
		b.err = fmt.Errorf("task #%d is already at the highest priority", t.ID)
		return b, nil
	}

	return b.executePriorityChange(t, b.cfg.Priorities[idx+1])
}

// lowerPriority decreases the selected task's priority by one level.
func (b *Board) lowerPriority() (tea.Model, tea.Cmd) {
	t := b.selectedTask()
	if t == nil {
		return b, nil
	}

	idx := b.cfg.PriorityIndex(t.Priority)
	if idx <= 0 {
		b.err = fmt.Errorf("task #%d is already at the lowest priority", t.ID)
		return b, nil
	}

	return b.executePriorityChange(t, b.cfg.Priorities[idx-1])
}

func (b *Board) executePriorityChange(t *task.Task, newPriority string) (tea.Model, tea.Cmd) {
	oldPriority := t.Priority
	oldUpdated := t.Updated
	taskID := t.ID
	t.Priority = newPriority
	t.Updated = time.Now()

	if err := task.Write(t.File, t); err != nil {
		b.err = fmt.Errorf("updating priority for task #%d: %w", taskID, err)
		t.Priority = oldPriority // revert
		t.Updated = oldUpdated
		return b, nil
	}

	board.LogMutation(b.cfg.Dir(), "priority", taskID, oldPriority+" -> "+newPriority)
	b.loadTasks()

	// After re-sort, find the task at its new position and follow it.
	col := b.currentColumn()
	if col != nil {
		for i, ct := range col.tasks {
			if ct.ID == taskID {
				b.activeRow = i
				break
			}
		}
	}
	b.ensureVisible()
	return b, nil
}

// indexOf returns the index of item in slice, or -1.
func indexOf(slice []string, item string) int {
	for i, s := range slice {
		if s == item {
			return i
		}
	}
	return -1
}

func (b *Board) executeMove(targetStatus string) (tea.Model, tea.Cmd) {
	t := b.selectedTask()
	if t == nil {
		b.view = viewBoard
		return b, nil
	}
	return b.executeMoveTask(t.ID, targetStatus, false)
}

func (b *Board) executeMoveTask(taskID int, targetStatus string, followTask bool) (tea.Model, tea.Cmd) {
	params := board.MoveParams{
		ID:        taskID,
		NewStatus: targetStatus,
	}

	// TUI actions represent the human operator, so an existing task claim is
	// accepted and preserved while moving. Unclaimed tasks still auto-claim
	// when entering a require_claim status.
	if claimedBy := b.taskClaimant(taskID); claimedBy != "" {
		params.Claimant = claimedBy
	} else if b.cfg.StatusRequiresClaim(targetStatus) {
		params.Claimant = tuiClaimant()
		params.SetClaim = true
	}

	_, moveErr := board.Move(b.cfg, params, b.now())

	b.view = viewBoard
	b.invalidatePointerState()
	b.loadTasks()
	if followTask {
		b.selectTask(taskID)
	}

	// Set error after loadTasks so it isn't cleared by a successful reload.
	if moveErr != nil {
		b.err = fmt.Errorf("moving task #%d: %w", taskID, moveErr)
	}
	return b, nil
}

func (b *Board) taskClaimant(taskID int) string {
	path, err := task.FindByID(b.cfg.TasksPath(), taskID)
	if err != nil {
		return ""
	}
	t, err := task.Read(path)
	if err != nil {
		return ""
	}
	return t.ClaimedBy
}

func (b *Board) executeDelete() (tea.Model, tea.Cmd) {
	_, deleteErr := board.Delete(b.cfg, b.deleteID, tuiClaimant(), b.now())

	b.view = viewBoard
	b.loadTasks()

	// Set error after loadTasks so it isn't cleared by a successful reload.
	if deleteErr != nil {
		b.err = fmt.Errorf("deleting task #%d: %w", b.deleteID, deleteErr)
	}
	return b, nil
}

// WatchPaths returns the paths that should be watched for file changes.
func (b *Board) WatchPaths() []string {
	paths := []string{b.cfg.TasksPath()}
	if b.cfg.Dir() != b.cfg.TasksPath() {
		paths = append(paths, b.cfg.Dir())
	}
	return paths
}

// --- Messages ---

// ReloadMsg is sent by the file watcher to trigger a board refresh.
type ReloadMsg struct{}

type errMsg struct{ err error }

// TickMsg is sent periodically to refresh duration displays.
type TickMsg struct{}

func tickCmd() tea.Cmd {
	return tea.Tick(tickInterval, func(time.Time) tea.Msg { return TickMsg{} })
}

// --- Styles ---

var (
	columnHeaderStyle = lipgloss.NewStyle().
				Bold(true).
				Foreground(lipgloss.Color("252")).
				Background(lipgloss.Color("236")).
				Padding(0, 1)

	activeColumnHeaderStyle = lipgloss.NewStyle().
				Bold(true).
				Foreground(lipgloss.Color("230")).
				Background(lipgloss.Color("62")).
				Padding(0, 1)

	dropTargetColumnHeaderStyle = lipgloss.NewStyle().
					Bold(true).
					Foreground(lipgloss.Color("232")).
					Background(lipgloss.Color("42")).
					Padding(0, 1)

	cardStyle = lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(lipgloss.Color("240")).
			Padding(0, 1).
			MarginBottom(0)

	activeCardStyle = lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(lipgloss.Color("62")).
			Padding(0, 1).
			MarginBottom(0)

	blockedCardStyle = lipgloss.NewStyle().
				Border(lipgloss.RoundedBorder()).
				BorderForeground(lipgloss.Color("196")).
				Padding(0, 1).
				MarginBottom(0)

	statusBarStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("241"))

	statusShortcutStyle = lipgloss.NewStyle().
				Bold(true).
				Underline(true).
				Foreground(lipgloss.Color("252"))

	errorStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("196")).
			Bold(true)

	priorityStyles = map[string]lipgloss.Style{
		"critical": lipgloss.NewStyle().Foreground(lipgloss.Color("196")).Bold(true),
		"high":     lipgloss.NewStyle().Foreground(lipgloss.Color("208")),
		"medium":   lipgloss.NewStyle().Foreground(lipgloss.Color("226")),
		"low":      lipgloss.NewStyle().Foreground(lipgloss.Color("242")),
	}

	dimStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("241"))

	// Narrow-mode tab strip styles (no padding — tab hit rects are computed
	// from rendered label widths).
	narrowTabStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("250")).
			Background(lipgloss.Color("238"))
	activeNarrowTabStyle = lipgloss.NewStyle().
				Bold(true).
				Foreground(lipgloss.Color("230")).
				Background(lipgloss.Color("62"))

	claimStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("44")).Bold(true)

	detailLabelStyle = lipgloss.NewStyle().Bold(true).Width(14) //nolint:mnd // label column width

	dialogPadY = 1
	dialogPadX = 2

	dialogStyle = lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(lipgloss.Color("62")).
			Padding(dialogPadY, dialogPadX)
)

// ageStyle returns a lipgloss style for the duration label based on the
// configured age thresholds. Thresholds are walked in reverse order (longest
// first) so the first match wins.
func (b *Board) ageStyle(d time.Duration) lipgloss.Style {
	thresholds := b.cfg.AgeThresholdsDuration()
	// Walk backwards: pick the highest threshold that the duration exceeds.
	for i := len(thresholds) - 1; i >= 0; i-- {
		if d >= thresholds[i].After {
			return lipgloss.NewStyle().Foreground(lipgloss.Color(thresholds[i].Color))
		}
	}
	return dimStyle
}

// --- View rendering ---

func (b *Board) viewBoard() string {
	if len(b.columns) == 0 {
		return "No statuses configured."
	}

	if b.narrow() {
		return b.viewBoardNarrow()
	}

	// Calculate column width.
	colWidth := b.columnWidth()

	// Render columns.
	renderedCols := make([]string, len(b.columns))
	renderedTargets := make([][]cardTarget, len(b.columns))
	for i, col := range b.columns {
		renderedCols[i], renderedTargets[i] = b.renderColumn(i, col, colWidth)
	}

	boardView := lipgloss.JoinHorizontal(lipgloss.Top, renderedCols...)

	targetHeight := b.height - b.chromeHeight()
	boardView = fitToHeight(boardView, targetHeight)
	b.captureBoardLayout(colWidth, targetHeight, renderedTargets)

	return b.withStatusBar(boardView)
}

// fitToHeight clamps boardView to targetHeight lines, trimming from the
// bottom (keeping headers at the top) or padding to fill. A non-positive
// targetHeight leaves the view unchanged.
func fitToHeight(boardView string, targetHeight int) string {
	if targetHeight <= 0 {
		return boardView
	}
	actual := strings.Count(boardView, "\n") + 1
	switch {
	case actual > targetHeight:
		viewLines := strings.SplitN(boardView, "\n", targetHeight+1)
		return strings.Join(viewLines[:targetHeight], "\n")
	case actual < targetHeight:
		return boardView + strings.Repeat("\n", targetHeight-actual)
	default:
		return boardView
	}
}

// withStatusBar appends the status bar (or the search input while searching)
// below boardView, separated by a blank line.
func (b *Board) withStatusBar(boardView string) string {
	bottom := b.renderStatusBar()
	if b.view == viewSearch {
		bottom = b.renderSearchBar()
	}
	return lipgloss.JoinVertical(lipgloss.Left, boardView, "", bottom)
}

// viewBoardNarrow renders the active column at full width under a tab strip
// of all columns — used when the terminal is too narrow for the multi-column
// board. Navigation keys are unchanged; with --mouse, tabs are tappable.
func (b *Board) viewBoardNarrow() string {
	if b.activeCol >= len(b.columns) {
		b.activeCol = len(b.columns) - 1
	}

	tabBar, tabTargets := b.renderNarrowTabBar()

	col := b.columns[b.activeCol]
	rendered, targets := b.renderColumn(b.activeCol, col, b.width)
	// The strip abbreviates names as needed; the active column keeps its full
	// header on its own line below.
	boardView := lipgloss.JoinVertical(lipgloss.Left, tabBar, rendered)

	targetHeight := b.height - b.chromeHeight()
	boardView = fitToHeight(boardView, targetHeight)
	b.captureNarrowBoardLayout(targetHeight, targets, tabTargets)

	return b.withStatusBar(boardView)
}

// renderNarrowTabBar renders the one-line column tab strip shown above the
// active column in narrow mode, and returns per-tab hit rects (row 0) for
// mouse taps. Names trim longest-first (no ellipsis) when the strip doesn't
// fit; at extreme widths it falls back to the compact ◂/▸ indicator.
func (b *Board) renderNarrowTabBar() (string, []columnTarget) {
	type tab struct {
		name  string
		count string
	}
	tabs := make([]tab, len(b.columns))
	for i, col := range b.columns {
		count := strconv.Itoa(len(col.tasks))
		if i == b.activeCol {
			if wip := b.cfg.WIPLimit(col.status); wip > 0 {
				count = fmt.Sprintf("%d/%d", len(col.tasks), wip)
			}
		}
		tabs[i] = tab{name: col.status, count: count}
	}

	const chipPad = 2 // each chip renders as " name count"; gap separates chips
	const gap = 1
	width := func() int {
		w := gap * (len(tabs) - 1)
		for _, t := range tabs {
			w += lipgloss.Width(t.name) + len(t.count) + chipPad
		}
		return w
	}

	// Trim the longest names first so only the names that must shrink do.
	const minNameWidth = 3
	for width() > b.width {
		longest, longestW := -1, minNameWidth
		for i, t := range tabs {
			if w := lipgloss.Width(t.name); w > longestW {
				longest, longestW = i, w
			}
		}
		if longest < 0 {
			// Everything is at minimum and it still doesn't fit.
			return b.renderNarrowCompactBar()
		}
		// Trim by display cells, not runes — a trailing wide rune spans two.
		runes := []rune(tabs[longest].name)
		target := lipgloss.Width(tabs[longest].name) - 1
		for len(runes) > 0 && lipgloss.Width(string(runes)) > target {
			runes = runes[:len(runes)-1]
		}
		tabs[longest].name = string(runes)
	}

	var sb strings.Builder
	targets := make([]columnTarget, 0, len(tabs))
	x := 0
	for i, t := range tabs {
		if i > 0 {
			sb.WriteString(strings.Repeat(" ", gap))
			x += gap
		}
		label := " " + t.name + " " + t.count
		w := lipgloss.Width(label)
		if i == b.activeCol {
			sb.WriteString(activeNarrowTabStyle.Render(label))
		} else {
			sb.WriteString(narrowTabStyle.Render(label))
		}
		targets = append(targets, columnTarget{
			col:    i,
			status: b.columns[i].status,
			rect:   rect{x0: x, y0: 0, x1: x + w, y1: 1},
		})
		x += w
	}
	return sb.String(), targets
}

// renderNarrowCompactBar is the tab strip's fallback for terminals too narrow
// to fit even abbreviated tabs: "◂ in-progress (3) ▸  4/6". The returned hit
// targets split the bar near its midpoint while always including the visible
// arrow for their direction.
func (b *Board) renderNarrowCompactBar() (string, []columnTarget) {
	col := b.columns[b.activeCol]
	headerText := fmt.Sprintf("%s (%d)", col.status, len(col.tasks))
	layout := layoutCompactNarrowHeader(
		headerText,
		b.activeCol > 0,
		b.activeCol < len(b.columns)-1,
		b.activeCol+1,
		len(b.columns),
		b.width,
	)
	rendered := activeColumnHeaderStyle.Padding(0).Width(b.width).Render(layout.text)

	var targets []columnTarget
	half := b.width / 2 //nolint:mnd // two tap zones centered near the middle
	switch {
	case layout.prevX >= 0 && layout.nextX >= 0:
		split := min(max(half, layout.prevX+1), layout.nextX)
		targets = append(targets, columnTarget{
			col:    b.activeCol - 1,
			status: b.columns[b.activeCol-1].status,
			rect:   rect{x0: 0, y0: 0, x1: split, y1: 1},
		})
		targets = append(targets, columnTarget{
			col:    b.activeCol + 1,
			status: b.columns[b.activeCol+1].status,
			rect:   rect{x0: split, y0: 0, x1: b.width, y1: 1},
		})
	case layout.prevX >= 0:
		targets = append(targets, columnTarget{
			col:    b.activeCol - 1,
			status: b.columns[b.activeCol-1].status,
			rect:   rect{x0: 0, y0: 0, x1: max(half, layout.prevX+1), y1: 1},
		})
	case layout.nextX >= 0:
		targets = append(targets, columnTarget{
			col:    b.activeCol + 1,
			status: b.columns[b.activeCol+1].status,
			rect:   rect{x0: min(half, layout.nextX), y0: 0, x1: b.width, y1: 1},
		})
	}
	return rendered, targets
}

type compactHeaderLayout struct {
	text         string
	prevX, nextX int
}

// compactNarrowHeader preserves the available navigation cues and position,
// truncating only the label between them. At widths too small for the full
// layout, arrows take priority over position and label text.
func compactNarrowHeader(label string, hasPrev, hasNext bool, current, total, width int) string {
	return layoutCompactNarrowHeader(label, hasPrev, hasNext, current, total, width).text
}

func layoutCompactNarrowHeader(
	label string,
	hasPrev, hasNext bool,
	current, total, width int,
) compactHeaderLayout {
	layout := compactHeaderLayout{prevX: -1, nextX: -1}
	if width <= 0 {
		return layout
	}

	left, right := "  ", "  "
	if hasPrev {
		left = "◂ "
		layout.prevX = 0
	}
	if hasNext {
		right = " ▸"
	}
	position := fmt.Sprintf(" %d/%d", current, total)
	fixedWidth := lipgloss.Width(left) + lipgloss.Width(right) + lipgloss.Width(position)
	if width <= fixedWidth {
		return compactNarrowControls(hasPrev, hasNext, current, total, width)
	}

	labelWidth := width - fixedWidth
	label = truncate(label, labelWidth)
	label += strings.Repeat(" ", max(0, labelWidth-lipgloss.Width(label)))
	if hasNext {
		layout.nextX = lipgloss.Width(left) + labelWidth + 1
	}
	layout.text = left + label + right + position
	return layout
}

func compactNarrowControls(hasPrev, hasNext bool, current, total, width int) compactHeaderLayout {
	layout := compactHeaderLayout{prevX: -1, nextX: -1}
	if width <= 0 {
		return layout
	}

	position := fmt.Sprintf("%d/%d", current, total)
	if !hasPrev && !hasNext {
		layout.text = truncateCells(position, width)
		layout.text += strings.Repeat(" ", max(0, width-lipgloss.Width(layout.text)))
		return layout
	}

	cells := []rune(strings.Repeat(" ", width))
	if hasPrev {
		cells[0] = '◂'
		layout.prevX = 0
	}
	if hasNext && (!hasPrev || width > 1) {
		cells[width-1] = '▸'
		layout.nextX = width - 1
	}

	start, end := 0, width
	if layout.prevX >= 0 {
		start++
	}
	if layout.nextX >= 0 {
		end--
	}
	positionWidth := lipgloss.Width(position)
	if positionWidth <= end-start {
		centeredStart := (width - positionWidth) / 2 //nolint:mnd // center within the compact bar
		positionStart := min(max(centeredStart, start), end-positionWidth)
		copy(cells[positionStart:], []rune(position))
	}

	layout.text = string(cells)
	return layout
}

// renderSearchBar renders the live search input line shown while the
// search input is focused.
func (b *Board) renderSearchBar() string {
	prefix := ""
	if b.showLevelState() {
		prefix = b.levelState() + " | "
	}
	line := truncate(prefix+b.searchInput.View()+"  "+dimStyle.Render("enter:keep  esc:clear"), b.width)
	return statusBarStyle.Render(line)
}

func (b *Board) columnWidth() int {
	if b.width == 0 || len(b.columns) == 0 {
		return 30 //nolint:mnd // default column width
	}
	// Total rendered width = w * numColumns (JoinHorizontal adds no gaps).
	w := b.width / len(b.columns)
	const maxColWidth = 50
	const minColWidth = 8 // card chrome (4) + minimum content (4)
	if w > maxColWidth {
		w = maxColWidth
	}
	if w < minColWidth {
		w = minColWidth
	}
	return w
}

func (b *Board) renderColumn(colIdx int, col column, width int) (string, []cardTarget) {
	// Header.
	headerText := fmt.Sprintf("%s (%d)", col.status, len(col.tasks))
	wip := b.cfg.WIPLimit(col.status)
	if wip > 0 {
		headerText = fmt.Sprintf("%s (%d/%d)", col.status, len(col.tasks), wip)
	}
	destinationCol, _, dragging := b.dragDestination()
	if dragging && colIdx == destinationCol {
		headerText = "→ " + headerText
	}
	// Truncate to fit within padding (1 left + 1 right).
	const headerPad = 2
	headerText = b.fitColumnHeader(colIdx, col.status, headerText, width-headerPad)

	var header string
	switch {
	case dragging && colIdx == destinationCol:
		header = dropTargetColumnHeaderStyle.Width(width).Render(headerText)
	case colIdx == b.activeCol:
		header = activeColumnHeaderStyle.Width(width).Render(headerText)
	default:
		header = columnHeaderStyle.Width(width).Render(headerText)
	}

	// Determine visible card range.
	maxVis := b.visibleCardsForColumn(&col, width)
	start := col.scrollOff
	end := start + maxVis
	if end > len(col.tasks) {
		end = len(col.tasks)
	}
	if start > len(col.tasks) {
		start = len(col.tasks)
	}

	parts := []string{header}
	var targets []cardTarget
	y := 1

	// Show "↑ N more" indicator if scrolled down.
	if start > 0 {
		indicator := fmt.Sprintf("  ↑ %d more", start)
		parts = append(parts, dimStyle.Width(width).Render(truncate(indicator, width)))
		y++
	}

	// Render visible cards.
	if len(col.tasks) == 0 {
		parts = append(parts, dimStyle.Width(width).Render("  (empty)"))
	} else {
		for rowIdx := start; rowIdx < end; rowIdx++ {
			t := col.tasks[rowIdx]
			active := colIdx == b.activeCol && rowIdx == b.activeRow
			parts = append(parts, b.renderCard(t, active, width))
			cardHeight := b.cardHeight(t, width)
			targets = append(targets, cardTarget{
				taskID: t.ID,
				col:    colIdx,
				row:    rowIdx,
				rect:   rect{x0: 0, y0: y, x1: width, y1: y + cardHeight},
			})
			y += cardHeight
		}
	}

	// Show "↓ N more" indicator if more cards below.
	if end < len(col.tasks) {
		remaining := len(col.tasks) - end
		indicator := fmt.Sprintf("  ↓ %d more", remaining)
		parts = append(parts, dimStyle.Width(width).Render(truncate(indicator, width)))
	}

	return lipgloss.JoinVertical(lipgloss.Left, parts...), targets
}

func (b *Board) fitColumnHeader(colIdx int, status, headerText string, width int) string {
	if b.narrow() && colIdx == b.activeCol &&
		lipgloss.Width(status) <= width &&
		lipgloss.Width(headerText) > width {
		return status
	}
	return truncate(headerText, width)
}

func (b *Board) renderCard(t *task.Task, active bool, width int) string {
	contentLines := b.cardContentLines(t, width)
	content := strings.Join(contentLines, "\n")

	// Pick style.
	style := cardStyle
	if t.Blocked {
		style = blockedCardStyle
	}
	if active {
		style = activeCardStyle
	}

	return style.Width(width - 2).Render(content) //nolint:mnd // border width
}

func (b *Board) cardHeight(t *task.Task, width int) int {
	contentLines := b.cardContentLines(t, width)
	return len(contentLines) + 2 //nolint:mnd // top and bottom borders
}

func (b *Board) cardContentLines(t *task.Task, width int) []string {
	// Card content.
	const cardChrome = 4 // border (2) + padding (2)
	cardWidth := width - cardChrome
	if cardWidth < 1 {
		cardWidth = 1
	}

	contentLines := b.cardTitleLines(t, cardWidth)

	// Configured fields + tags line. The default keeps the existing priority style.
	details := propertyCardFields(t, b.cfg, cardWidth)

	if len(t.Tags) > 0 {
		tagStr := strings.Join(t.Tags, ",")
		tagMaxLen := cardWidth / tagMaxFraction
		if len(tagStr) > tagMaxLen {
			switch {
			case tagMaxLen > 3: //nolint:mnd // room for "..."
				tagStr = tagStr[:tagMaxLen-3] + "..."
			case tagMaxLen > 0:
				tagStr = tagStr[:tagMaxLen]
			default:
				tagStr = ""
			}
		}
		if tagStr != "" {
			details = append(details, dimStyle.Render(tagStr))
		}
	}

	if t.Due != nil {
		details = append(details, dimStyle.Render("due:"+t.Due.String()))
	}

	if b.cfg.StatusShowDuration(t.Status) {
		ageDur := b.now().Sub(t.Updated)
		age := humanDuration(ageDur)
		details = append(details, b.ageStyle(ageDur).Render(age))
	}

	detailLine := strings.Join(details, " ")
	fields := b.cfg.CardFields()
	if len(fields) != 1 || fields[0] != "priority" {
		detailLine = ansi.Truncate(detailLine, cardWidth, "...")
	}
	contentLines = append(contentLines, detailLine)

	// Claim info on a dedicated line only for claimed tasks.
	if t.ClaimedBy != "" {
		contentLines = append(contentLines, claimStyle.Render("@"+t.ClaimedBy))
	}

	return contentLines
}

// wrapTitle2 splits a title across maxLines lines with different widths:
// firstWidth for the first line (shares space with the ID prefix),
// restWidth for continuation lines (uses full card width).
func wrapTitle2(title string, firstWidth, restWidth, maxLines int) []string {
	if maxLines < 1 {
		maxLines = 1
	}
	if lipgloss.Width(title) <= firstWidth || maxLines == 1 {
		return []string{truncate(title, firstWidth)}
	}

	words := strings.Fields(title)
	lines := make([]string, 0, wrapLinesCap(maxLines))
	var current strings.Builder

	for i, word := range words {
		lineWidth := restWidth
		if len(lines) == 0 {
			lineWidth = firstWidth
		}

		if current.Len() == 0 {
			current.WriteString(word)
			continue
		}
		if lipgloss.Width(current.String())+1+lipgloss.Width(word) <= lineWidth {
			current.WriteByte(' ')
			current.WriteString(word)
		} else {
			lines = append(lines, truncate(current.String(), lineWidth))
			current.Reset()
			current.WriteString(word)
			if len(lines) == maxLines-1 {
				// Last line: append all remaining words.
				for _, w := range words[i+1:] {
					current.WriteByte(' ')
					current.WriteString(w)
				}
				break
			}
		}
	}
	if current.Len() > 0 {
		w := restWidth
		if len(lines) == 0 {
			w = firstWidth
		}
		lines = append(lines, truncate(current.String(), w))
	}
	return lines
}

// wrapTitle splits a title across maxLines lines, word-wrapping at word
// boundaries. Each line is at most maxWidth characters.
func wrapTitle(title string, maxWidth, maxLines int) []string {
	if maxLines < 1 {
		maxLines = 1
	}
	if lipgloss.Width(title) <= maxWidth || maxLines == 1 {
		return []string{truncate(title, maxWidth)}
	}

	words := strings.Fields(title)
	lines := make([]string, 0, wrapLinesCap(maxLines))
	var current strings.Builder

	for i, word := range words {
		if current.Len() == 0 {
			current.WriteString(word)
			continue
		}
		if lipgloss.Width(current.String())+1+lipgloss.Width(word) <= maxWidth {
			current.WriteByte(' ')
			current.WriteString(word)
		} else {
			lines = append(lines, truncate(current.String(), maxWidth))
			current.Reset()
			current.WriteString(word)
			if len(lines) == maxLines-1 {
				// Last line: append all remaining words.
				for _, w := range words[i+1:] {
					current.WriteByte(' ')
					current.WriteString(w)
				}
				break
			}
		}
	}
	if current.Len() > 0 {
		lines = append(lines, truncate(current.String(), maxWidth))
	}
	return lines
}

func wrapLinesCap(maxLines int) int {
	const defaultCap = 8
	const maxCap = 64

	switch {
	case maxLines < 1:
		return 1
	case maxLines < defaultCap:
		return maxLines
	case maxLines > maxCap:
		return defaultCap
	default:
		return defaultCap
	}
}

func (b *Board) renderStatusBar() string {
	if _, status, dragging := b.dragDestination(); dragging {
		hint := fmt.Sprintf(" Move #%d → %s — release to move", b.pointer.taskID, status)
		hint = statusBarStyle.Render(truncate(hint, b.width))
		if b.err != nil {
			errStr := errorStyle.Render(truncate("Error: "+b.err.Error(), b.width))
			return errStr + "\n" + hint
		}
		return hint
	}

	total := len(b.tasks)
	arrow := "↑"
	if b.sortReverse {
		arrow = "↓"
	}

	cardLabel := "cards"
	if total == 1 {
		cardLabel = "card"
	}
	parts := []statusBarPart{{text: fmt.Sprintf(" %d %s | ", total, cardLabel)}}
	if b.showLevelState() {
		parts = appendStatusShortcut(parts, "v", b.levelState())
		parts = append(parts, statusBarPart{text: " | "})
	}
	parts = appendStatusShortcut(parts, "?", "help")
	if b.mouseEnabled {
		parts = append(parts, statusBarPart{text: " | mouse"})
	}
	if b.filterQuery != "" {
		parts = append(parts, statusBarPart{text: fmt.Sprintf(" | filter:%q", b.filterQuery)})
	}
	parts = append(parts, statusBarPart{text: " | "})
	actions := [][2]string{
		{"c", "create"},
		{"e", "edit"},
		{"m", "move"},
		{"+/-", "priority"},
		{"d", "delete"},
		{"s", fmt.Sprintf("sort[%s%s]", b.sortField, arrow)},
		{"/", "search"},
		{"q", "quit"},
	}
	for i, action := range actions {
		if i > 0 {
			parts = append(parts, statusBarPart{text: " "})
		}
		parts = appendStatusShortcut(parts, action[0], action[1])
	}
	status := renderStatusBarParts(parts, b.width)

	if b.err != nil {
		errStr := errorStyle.Render(truncate("Error: "+b.err.Error(), b.width))
		return errStr + "\n" + status
	}

	return status
}

type statusBarPart struct {
	text     string
	shortcut bool
}

func appendStatusShortcut(parts []statusBarPart, shortcut, label string) []statusBarPart {
	if len([]rune(shortcut)) == 1 {
		if idx := strings.Index(label, shortcut); idx >= 0 {
			parts = append(parts,
				statusBarPart{text: label[:idx]},
				statusBarPart{text: shortcut, shortcut: true},
				statusBarPart{text: label[idx+len(shortcut):]},
			)
			return parts
		}
	}
	return append(parts,
		statusBarPart{text: shortcut, shortcut: true},
		statusBarPart{text: " " + label},
	)
}

func renderStatusBarParts(parts []statusBarPart, width int) string {
	var plain strings.Builder
	for _, part := range parts {
		plain.WriteString(part.text)
	}

	full := plain.String()
	clipped := truncate(full, width)
	prefix := clipped
	tail := ""
	if clipped != full {
		prefix = strings.TrimSuffix(clipped, "...")
		tail = "..."
	}

	remaining := len(prefix)
	var rendered strings.Builder
	for _, part := range parts {
		if remaining == 0 {
			break
		}
		text := part.text
		if len(text) > remaining {
			text = text[:remaining]
		}
		style := statusBarStyle
		if part.shortcut {
			style = statusShortcutStyle
		}
		rendered.WriteString(style.Render(text))
		remaining -= len(text)
	}
	if tail != "" {
		rendered.WriteString(statusBarStyle.Render(tail))
	}
	return rendered.String()
}

func (b *Board) viewDetail() string {
	t := b.detailTask
	if t == nil {
		return "No task selected."
	}

	doc := b.detailDocument(t)
	lines := doc.lines

	// Reserve space for the blank separator line and the fixed status hint.
	viewHeight := b.detailViewportHeight(len(lines))

	// Build the status hint (always visible at bottom).
	hint := "esc/backspace:back  q:board"
	if len(doc.relations) > 0 {
		hint += "  tab:relations  enter:open"
	}
	hint += "  e:edit"
	if len(lines) > viewHeight {
		hint += "  j/k:scroll  g/G:top/bottom"
	}

	// Apply viewport scrolling and clamp stored offset so subsequent key
	// presses start from the correct position (prevents overshoot past end).
	off := b.detailScrollOff
	maxOff := len(lines) - viewHeight
	if maxOff < 0 {
		maxOff = 0
	}
	if off > maxOff {
		off = maxOff
		b.detailScrollOff = off
	}

	end := off + viewHeight
	if end > len(lines) {
		end = len(lines)
	}

	visible := strings.Join(lines[off:end], "\n")
	if !b.mouseEnabled {
		return visible + "\n\n" + dimStyle.Render(truncate(hint, b.width))
	}

	hint = "← Back  " + hint
	renderedLines := end - off
	if renderedLines < viewHeight {
		visible += strings.Repeat("\n", viewHeight-renderedLines)
	}
	backWidth := min(lipgloss.Width("← Back"), b.width)
	if backWidth > 0 && b.height > 0 {
		b.layout.back = &backTarget{
			rect: rect{x0: 0, y0: b.height - 1, x1: backWidth, y1: b.height},
		}
	}
	b.captureRelationLayout(doc, off, end)
	return visible + "\n\n" + dimStyle.Render(truncate(hint, b.width))
}

func (b *Board) detailLines(t *task.Task) []string {
	return b.detailDocument(t).lines
}

// intraWordHyphen matches a hyphen between two word characters (inside compound
// words like "chunk-index-eval"), but not markdown syntax like "- list item".
var intraWordHyphen = regexp.MustCompile(`(\w)-(\w)`) //nolint:gochecknoglobals // compiled regex

// nonBreakingHyphen (U+2011) looks identical to a regular hyphen but is not
// treated as a line-break opportunity by word-wrap algorithms.
const nonBreakingHyphen = "\u2011"

// renderMarkdown renders body text as terminal-friendly markdown using glamour.
// Single newlines are preserved as hard line breaks via WithPreservedNewLines.
// Intra-word hyphens are temporarily replaced with non-breaking hyphens to
// prevent glamour's word wrapper from creating short orphan line fragments.
func renderMarkdown(body string, width int) string {
	return renderMarkdownForBackground(body, width, lipgloss.HasDarkBackground())
}

func renderMarkdownForBackground(body string, width int, darkBackground bool) string {
	// Pre-process: protect intra-word hyphens from line breaking.
	body = intraWordHyphen.ReplaceAllString(body, "${1}"+nonBreakingHyphen+"${2}")

	style := glamourstyles.LightStyleConfig
	if darkBackground {
		style = glamourstyles.DarkStyleConfig
	}
	// Keep the document foreground tied to the terminal default instead of
	// baking in the palette's light or dark body color. Terminals update their
	// default foreground when their theme changes, so an already-running TUI
	// stays readable even though Lip Gloss caches its background detection.
	style.Document.Color = nil

	r, err := glamour.NewTermRenderer(
		glamour.WithStyles(style),
		glamour.WithWordWrap(width),
		glamour.WithPreservedNewLines(),
	)
	if err != nil {
		return lipgloss.NewStyle().Width(width).Render(body)
	}
	out, err := r.Render(body)
	if err != nil {
		return lipgloss.NewStyle().Width(width).Render(body)
	}

	// Post-process: restore regular hyphens.
	out = strings.ReplaceAll(out, nonBreakingHyphen, "-")

	return strings.TrimRight(out, "\n")
}

// unescapeBody replaces literal escape sequences in body text with their
// corresponding whitespace characters. This handles bodies set via CLI flags
// where \n and \t are passed as literal two-character sequences.
func unescapeBody(s string) string {
	r := strings.NewReplacer(
		`\n`, "\n",
		`\t`, "\t",
		`\r`, "",
		`\\`, `\`,
	)
	return r.Replace(s)
}

// detailMetadataLines renders optional metadata fields (class, assignee, tags, relations, etc.).
func detailMetadataLines(t *task.Task) []string {
	var lines []string
	if t.Class != "" {
		lines = append(lines, detailLabelStyle.Render("Class:")+"  "+t.Class)
	}
	if t.Assignee != "" {
		lines = append(lines, detailLabelStyle.Render("Assignee:")+"  "+t.Assignee)
	}
	if len(t.Tags) > 0 {
		lines = append(lines, detailLabelStyle.Render("Tags:")+"  "+strings.Join(t.Tags, ", "))
	}
	if len(t.DependsOn) > 0 {
		deps := make([]string, len(t.DependsOn))
		for i, d := range t.DependsOn {
			deps[i] = "#" + strconv.Itoa(d)
		}
		lines = append(lines, detailLabelStyle.Render("Depends on:")+"  "+strings.Join(deps, ", "))
	}
	if t.Due != nil {
		lines = append(lines, detailLabelStyle.Render("Due:")+"  "+t.Due.String())
	}
	if t.Estimate != "" {
		lines = append(lines, detailLabelStyle.Render("Estimate:")+"  "+t.Estimate)
	}
	return lines
}

// detailTimestampLines renders timestamps and claim info.
func detailTimestampLines(t *task.Task) []string {
	const timeFmt = "2006-01-02 15:04"
	lines := []string{
		detailLabelStyle.Render("Created:") + "  " + t.Created.Format(timeFmt),
		detailLabelStyle.Render("Updated:") + "  " + t.Updated.Format(timeFmt),
	}
	if t.ClaimedBy != "" {
		lines = append(lines, detailLabelStyle.Render("Claimed:")+"  "+claimStyle.Render(t.ClaimedBy))
	}
	if t.ClaimedAt != nil {
		lines = append(lines, detailLabelStyle.Render("Claimed at:")+"  "+t.ClaimedAt.Format(timeFmt))
	}
	if t.Started != nil {
		lines = append(lines, detailLabelStyle.Render("Started:")+"  "+t.Started.Format(timeFmt))
	}
	if t.Completed != nil {
		lines = append(lines, detailLabelStyle.Render("Completed:")+"  "+t.Completed.Format(timeFmt))
	}
	if t.Started != nil && t.Completed != nil {
		lines = append(lines, detailLabelStyle.Render("Duration:")+"  "+humanDuration(t.Completed.Sub(*t.Started)))
	}
	return lines
}

func (b *Board) viewMoveDialog() string {
	t := b.selectedTask()
	title := "Move task"
	if t != nil {
		title = fmt.Sprintf("Move #%d to:", t.ID)
	}

	var items []string
	for i, s := range b.moveStatuses {
		cursor := "  "
		if i == b.moveCursor {
			cursor = "> "
		}
		line := cursor + s
		if t != nil && s == t.Status {
			line += " (current)"
		}
		items = append(items, line)
	}

	content := lipgloss.NewStyle().Bold(true).Render(title) + "\n\n" +
		strings.Join(items, "\n") + "\n\n" +
		dimStyle.Render("enter:select  esc:cancel")

	return dialogStyle.Render(content)
}

func (b *Board) viewDeleteConfirm() string {
	content := errorStyle.Render("Delete task?") + "\n\n" +
		fmt.Sprintf("  #%d: %s", b.deleteID, b.deleteTitle) + "\n\n" +
		dimStyle.Render("y:yes  n:no")

	return dialogStyle.Render(content)
}

func (b *Board) viewCreateDialog() string {
	if b.imagePrompt {
		return dialogStyle.Render(b.viewImagePrompt())
	}
	headerText := "Create task in " + b.createStatus
	if b.createIsEdit {
		headerText = fmt.Sprintf("Edit task #%d in %s", b.createEditID, b.createStatus)
	}
	header := lipgloss.NewStyle().Bold(true).Render(headerText)
	stepLabel := dimStyle.Render(fmt.Sprintf("  Step %d/%d: %s",
		b.createStep+1, stepCount, b.stepName()))

	var body string
	switch b.createStep {
	case stepTitle:
		body = b.viewCreateTitle()
	case stepBody:
		body = b.viewCreateBody()
	case stepPriority:
		body = b.viewCreatePriority()
	case stepTags:
		body = b.viewCreateTagsStep()
	}

	hint := b.createHint()

	content := header + stepLabel + "\n\n" + body + "\n\n" + dimStyle.Render(hint)
	return dialogStyle.Render(b.imageFeedback(content))
}

func (b *Board) stepName() string {
	switch b.createStep {
	case stepTitle:
		return "Title"
	case stepBody:
		return "Body"
	case stepPriority:
		return "Priority"
	case stepTags:
		return "Tags"
	default:
		return ""
	}
}

func (b *Board) createHint() string {
	action := "create"
	if b.createIsEdit {
		action = "save"
	}

	switch b.createStep {
	case stepTitle:
		return fmt.Sprintf("ctrl+v:paste  ctrl+o:image file\ntab:next  enter:%s  esc:cancel", action)
	case stepBody:
		return fmt.Sprintf("ctrl+v:paste  ctrl+o:image file\ntab:next  shift+tab:back  enter:%s  esc:cancel", action)
	case stepPriority:
		return fmt.Sprintf("↑/↓:select  tab:next  shift+tab:back  enter:%s  esc:cancel", action)
	case stepTags:
		return fmt.Sprintf("shift+tab:back  enter:%s  esc:cancel", action)
	default:
		return "esc:cancel"
	}
}

func (b *Board) viewCreateTitle() string {
	b.applyCreateInputLayout()
	return b.renderLabeledCreateInput("Title: ", b.createTitleInput.View())
}

func (b *Board) viewCreateBody() string {
	b.applyCreateInputLayout()
	return b.renderLabeledCreateInput("Body: ", b.createBodyInput.View())
}

func (b *Board) viewCreatePriority() string {
	label := lipgloss.NewStyle().Bold(true).Render("Priority:")
	var items []string
	for i, p := range b.cfg.Priorities {
		cursor := "  "
		if i == b.createPriority {
			cursor = "> "
		}
		pStyle, ok := priorityStyles[p]
		if !ok {
			pStyle = dimStyle
		}
		items = append(items, cursor+pStyle.Render(p))
	}
	return label + "\n" + strings.Join(items, "\n")
}

func (b *Board) viewCreateTagsStep() string {
	hint := dimStyle.Render("(comma-separated)")
	b.applyCreateInputLayout()
	return b.renderLabeledCreateInput("Tags: ", b.createTagsInput.View()) + "  " + hint
}

func (b *Board) createInputWidth(label string) int {
	width := b.width
	if width <= 0 {
		width = 120
	}

	labelWidth := lipgloss.Width(label)
	inputWidth := width/2 - labelWidth - createInputOverhead
	if inputWidth < 1 {
		inputWidth = 1
	}
	return inputWidth
}

func (b *Board) renderLabeledCreateInput(label, value string) string {
	value = strings.TrimRight(value, "\n")
	indent := strings.Repeat(" ", lipgloss.Width(label))
	labelStyle := lipgloss.NewStyle().Bold(true)

	lines := strings.Split(value, "\n")
	lines[0] = labelStyle.Render(label) + lines[0]
	for i := 1; i < len(lines); i++ {
		lines[i] = indent + lines[i]
	}

	return strings.Join(lines, "\n")
}

func (b *Board) viewHelp() string {
	help := []struct{ key, desc string }{
		{"←/h", "Move to left column"},
		{"→/l", "Move to right column"},
		{"tab", "Next column; in detail, next relation (shift+tab reverses)"},
		{"↓/j", "Move cursor down"},
		{"↑/k", "Move cursor up"},
		{"enter", "Board: show detail; details: open focused relation"},
		{"c", "Create new task in column"},
		{"e", "Edit selected or open task (same flow as create)"},
		{"E", "Open selected task in $VISUAL, $EDITOR, or vi"},
		{keyCtrlV, "In title/body: paste clipboard image or text (macOS images)"},
		{keyCtrlO, "In title/body: import a local image file"},
		{"m", "Move task (status picker)"},
		{"n", "Move task to next status"},
		{"p", "Move task to previous status"},
		{"+/=", "Raise task priority"},
		{"-/_", "Lower task priority"},
		{"d", "Delete task"},
		{"s", "Cycle sort field (priority/created/updated/title)"},
		{"S", "Reverse sort direction"},
		{"/", "Title/tag search; #12 ID prefix, #12 + space exact"},
		{"v", "Cycle exact hierarchy levels in board mode"},
		{"r", "Refresh board"},
		{"?", "Show this help"},
		{"esc/q", "Quit; in detail, esc/backspace back, q returns to board"},
		{"ctrl+c", "Force quit"},
	}
	if b.mouseEnabled {
		help = append(help,
			struct{ key, desc string }{"click", "Select task; double-click opens detail"},
			struct{ key, desc string }{"drag", "Release a card over another column to move it"},
			struct{ key, desc string }{"wheel", "Move selection or scroll task detail"},
		)
	}

	var lines []string
	lines = append(lines, lipgloss.NewStyle().Bold(true).Render("Keyboard Shortcuts"))
	lines = append(lines, "")

	for _, h := range help {
		keyStyle := lipgloss.NewStyle().Bold(true).Width(12) //nolint:mnd // key column width
		lines = append(lines, keyStyle.Render(h.key)+"  "+h.desc)
	}

	lines = append(lines, "")
	lines = append(lines, dimStyle.Render("Press any key to close"))

	return dialogStyle.Render(strings.Join(lines, "\n"))
}

func (b *Board) viewDebugScreen() string {
	labelStyle := lipgloss.NewStyle().Bold(true).Width(16) //nolint:mnd // debug label width
	var lines []string

	lines = append(lines, lipgloss.NewStyle().Bold(true).Render("Debug Info"))
	lines = append(lines, "")
	lines = append(lines, labelStyle.Render("Terminal:")+"  "+
		strconv.Itoa(b.width)+"x"+strconv.Itoa(b.height))
	lines = append(lines, labelStyle.Render("Active col:")+"  "+
		strconv.Itoa(b.activeCol))
	lines = append(lines, labelStyle.Render("Active row:")+"  "+
		strconv.Itoa(b.activeRow))
	lines = append(lines, labelStyle.Render("Columns:")+"  "+
		strconv.Itoa(len(b.columns)))
	lines = append(lines, labelStyle.Render("Total tasks:")+"  "+
		strconv.Itoa(len(b.tasks)))

	col := b.currentColumn()
	if col != nil {
		lines = append(lines, labelStyle.Render("Column:")+"  "+col.status)
		lines = append(lines, labelStyle.Render("Col tasks:")+"  "+
			strconv.Itoa(len(col.tasks)))
		lines = append(lines, labelStyle.Render("Scroll off:")+"  "+
			strconv.Itoa(col.scrollOff))
	}

	if t := b.selectedTask(); t != nil {
		lines = append(lines, labelStyle.Render("Selected:")+"  #"+
			strconv.Itoa(t.ID)+" "+t.Title)
	}

	lines = append(lines, "")
	lines = append(lines, dimStyle.Render("ctrl+d/esc/q: close"))

	return dialogStyle.Render(strings.Join(lines, "\n"))
}

func truncate(s string, maxLen int) string {
	if maxLen <= 0 {
		return ""
	}
	if lipgloss.Width(s) <= maxLen {
		return s
	}
	if maxLen < 4 { //nolint:mnd // no room for a three-cell ellipsis
		return truncateCells(s, maxLen)
	}
	// Slice by runes to avoid breaking multi-byte UTF-8 characters.
	runes := []rune(s)
	target := maxLen - 3 //nolint:mnd // room for "..."
	if target > len(runes) {
		target = len(runes)
	}
	// Trim runes from the end until the display width fits.
	for target > 0 && lipgloss.Width(string(runes[:target])) > maxLen-3 {
		target--
	}
	return string(runes[:target]) + "..."
}

func truncateCells(s string, maxWidth int) string {
	if maxWidth <= 0 {
		return ""
	}
	runes := []rune(s)
	for len(runes) > 0 && lipgloss.Width(string(runes)) > maxWidth {
		runes = runes[:len(runes)-1]
	}
	return string(runes)
}

// humanDuration formats a duration as a compact human-readable string.
// Examples: "<1m", "5m", "2h", "3d", "2w", "3mo", "1y".
func humanDuration(d time.Duration) string {
	const (
		day   = 24 * time.Hour
		week  = 7 * day
		month = 30 * day
		year  = 365 * day
	)

	switch {
	case d < time.Minute:
		return "<1m"
	case d < time.Hour:
		return strconv.Itoa(int(d.Minutes())) + "m"
	case d < day:
		return strconv.Itoa(int(d.Hours())) + "h"
	case d < week:
		return strconv.Itoa(int(d/day)) + "d"
	case d < month:
		return strconv.Itoa(int(d/week)) + "w"
	case d < year:
		return strconv.Itoa(int(d/month)) + "mo"
	default:
		return strconv.Itoa(int(d/year)) + "y"
	}
}
