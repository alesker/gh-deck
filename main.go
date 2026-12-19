package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/term"
	"github.com/cli/go-gh/v2/pkg/auth"
	ghconfig "github.com/cli/go-gh/v2/pkg/config"
	"github.com/cli/go-gh/v2/pkg/repository"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "gh-deck:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	flags := flag.NewFlagSet("gh deck", flag.ContinueOnError)
	configPath := flags.String("config", "", "path to the YAML config (default: deck.yml in the GitHub CLI config directory)")
	flags.Usage = func() {
		fmt.Fprintln(flags.Output(), "Usage: gh deck [--config PATH]")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected argument %q", flags.Arg(0))
	}

	path := *configPath
	if path == "" {
		path = filepath.Join(ghconfig.ConfigDir(), "deck.yml")
	}
	cfg, err := loadConfig(path)
	if errors.Is(err, os.ErrNotExist) && *configPath == "" {
		cfg, err = defaultConfig(), nil
	}
	if err != nil {
		return err
	}

	host, _ := auth.DefaultHost()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m := newDeck(ctx, host, currentRepo(ctx), cfg)
	m.reportAppearance = term.IsTerminal(os.Stdout.Fd())
	_, err = tea.NewProgram(m, tea.WithContext(ctx)).Run()
	if errors.Is(err, tea.ErrInterrupted) {
		err = nil
	}
	if m.reportAppearance {
		_, resetErr := os.Stdout.WriteString(ansi.ResetModeLightDark)
		err = errors.Join(err, resetErr)
	}
	return err
}

func currentRepo(ctx context.Context) *repository.Repository {
	// Current also accepts GH_REPO outside a checkout. Only show the tab in a worktree.
	if err := exec.CommandContext(ctx, "git", "rev-parse", "--show-toplevel").Run(); err != nil {
		return nil
	}
	repo, err := repository.Current()
	if err != nil {
		return nil
	}
	return &repo
}
