package cmd

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/spf13/cobra"

	"github.com/antopolskiy/kanban-md/internal/clierr"
	"github.com/antopolskiy/kanban-md/internal/config"
	"github.com/antopolskiy/kanban-md/internal/tui"
	"github.com/antopolskiy/kanban-md/internal/watcher"
)

var tuiCmd = newTUICommand()

func newTUICommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "tui",
		Short: "Open the interactive board UI",
		Long: `Launches the interactive terminal UI for browsing and managing the
kanban board. The board live-reloads when task files change on disk.

Navigate with arrow keys or vim-style h/j/k/l, press ? for help.`,
		RunE: runTUI,
	}
	addTUIFlags(cmd)
	return cmd
}

func addTUIFlags(cmd *cobra.Command) {
	cmd.Flags().Bool("hide-empty-columns", false, "hide empty columns in TUI (overrides config)")
	cmd.Flags().Bool("show-empty-columns", false, "show empty columns in TUI (overrides config)")
	cmd.Flags().Bool("mouse", false, "enable mouse navigation in TUI")
	cmd.Flags().Bool("narrow", false, "force single-column (narrow) layout at any width")
	cmd.Flags().String("sort", "", "initial sort field for this run (priority, created, updated, title; overrides config)")
}

func init() {
	rootCmd.AddCommand(tuiCmd)
}

// RunTUI launches the interactive TUI.
func RunTUI(dir string) error {
	if dir != "" {
		flagDir = dir
	}
	return runTUI(newTUICommand(), nil)
}

func runTUI(cmd *cobra.Command, _ []string) error {
	if cmd == nil {
		cmd = newTUICommand()
	}

	cfg, err := loadConfig()
	if err != nil {
		if isBoardNotFound(err) {
			cfg, err = offerInitTUI()
			if err != nil {
				return err
			}
		} else {
			return err
		}
	}

	hideEmptyColumns, err := resolveHideEmptyColumns(cmd, cfg)
	if err != nil {
		return err
	}
	sortField, err := resolveSortField(cmd, cfg)
	if err != nil {
		return err
	}

	mouseEnabled, err := cmd.Flags().GetBool("mouse")
	if err != nil {
		return err
	}

	forceNarrow, err := cmd.Flags().GetBool("narrow")
	if err != nil {
		return err
	}

	cfg.TUI.SortField = sortField // --sort overrides config for this run only; not saved
	model := tui.NewBoard(cfg)
	model.SetHideEmptyColumns(hideEmptyColumns)
	model.SetMouseEnabled(mouseEnabled)
	model.SetNarrowThreshold(cfg.TUI.NarrowThreshold)
	model.SetForceNarrow(forceNarrow)

	programOptions := []tea.ProgramOption{tea.WithAltScreen()}
	if mouseEnabled {
		programOptions = append(programOptions, tea.WithMouseCellMotion())
	}
	p := tea.NewProgram(model, programOptions...)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go startTUIWatcher(ctx, model, p)

	_, err = p.Run()
	return err
}

func resolveHideEmptyColumns(cmd *cobra.Command, cfg *config.Config) (bool, error) {
	hideEmptyColumns := cfg.TUI.HideEmptyColumns
	if cmd == nil {
		return hideEmptyColumns, nil
	}

	hideChanged := cmd.Flags().Changed("hide-empty-columns")
	showChanged := cmd.Flags().Changed("show-empty-columns")
	if hideChanged && showChanged {
		return false, clierr.New(clierr.StatusConflict, "cannot use --hide-empty-columns and --show-empty-columns together")
	}

	if hideChanged {
		v, err := cmd.Flags().GetBool("hide-empty-columns")
		if err != nil {
			return false, err
		}
		return v, nil
	}
	if showChanged {
		return false, nil
	}
	return hideEmptyColumns, nil
}

func resolveSortField(cmd *cobra.Command, cfg *config.Config) (string, error) {
	if cmd != nil && cmd.Flags().Changed("sort") {
		field, err := cmd.Flags().GetString("sort")
		if err != nil {
			return "", err
		}
		if !config.IsValidTUISortField(field) {
			return "", clierr.Newf(clierr.InvalidInput,
				"invalid --sort %q: must be one of %s", field, strings.Join(config.TUISortFields, ", "))
		}
		return field, nil
	}
	return cfg.SortField(), nil
}

func isBoardNotFound(err error) bool {
	var cliErr *clierr.Error
	return errors.As(err, &cliErr) && cliErr.Code == clierr.BoardNotFound
}

func offerInitTUI() (*config.Config, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return nil, fmt.Errorf("getting working directory: %w", err)
	}
	name := filepath.Base(cwd)
	kanbanDir := filepath.Join(cwd, config.DefaultDir)

	fmt.Printf("No kanban board found. Create one in %s? [Y/n] ", kanbanDir)
	reader := bufio.NewReader(os.Stdin)
	answer, _ := reader.ReadString('\n')
	answer = strings.TrimSpace(strings.ToLower(answer))

	if answer != "" && answer != "y" && answer != "yes" {
		return nil, errors.New("no board found — run 'kanban-md init' to create one")
	}

	cfg, err := config.Init(kanbanDir, name)
	if err != nil {
		return nil, fmt.Errorf("initializing board: %w", err)
	}

	fmt.Printf("Board %q created in %s\n", name, kanbanDir)
	if err := offerAddKanbanToGitignore(kanbanDir); err != nil {
		return nil, err
	}
	return cfg, nil
}

func startTUIWatcher(ctx context.Context, model *tui.Board, p *tea.Program) {
	paths := model.WatchPaths()
	w, err := watcher.New(paths, func() {
		p.Send(tui.ReloadMsg{})
	})
	if err != nil {
		return // non-fatal: TUI works without live refresh
	}
	defer w.Close()
	w.Run(ctx, nil)
}
