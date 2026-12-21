package tui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"time"

	"gh-deck/internal/github"
	"gh-deck/internal/pullrequest"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/term"
	"github.com/cli/go-gh/v2/pkg/auth"
	"github.com/cli/go-gh/v2/pkg/repository"
)

type deck struct {
	ctx              context.Context
	queueHost        string
	queue            *prView
	views            []*prView
	active           *prView
	reportAppearance bool
	refreshInterval  time.Duration
	limits           map[string]*github.RateLimit
	shortcuts        []shortcut
	input            textinput.Model
	width            int
	height           int
}

type refreshTick struct{}

type deckLoaded struct {
	view       *prView
	generation uint64
	results    pullrequest.Results
	err        error
}

func Run(ctx context.Context, host string, repo *repository.Repository, cfg Config) error {
	m := newDeck(ctx, host, repo, cfg)
	m.reportAppearance = term.IsTerminal(os.Stdout.Fd())
	_, err := tea.NewProgram(m, tea.WithContext(ctx)).Run()
	if errors.Is(err, tea.ErrInterrupted) {
		err = nil
	}
	if m.reportAppearance {
		_, resetErr := os.Stdout.WriteString(ansi.ResetModeLightDark)
		err = errors.Join(err, resetErr)
	}
	return err
}

func newDeck(ctx context.Context, host string, repo *repository.Repository, cfg Config) *deck {
	m := &deck{
		ctx: ctx, queueHost: host, input: newPRInput(),
		refreshInterval: cfg.RefreshInterval, shortcuts: cfg.Keybindings.PRs,
		queue: newPRView("PRs on deck", nil), limits: make(map[string]*github.RateLimit),
	}
	if repo != nil {
		m.views = append(m.views, newPRView("Current repo", repo))
	}
	m.views = append(m.views, m.queue)
	m.active = m.views[0]
	m.active.grid.Focus()
	return m
}

func (m *deck) Init() tea.Cmd {
	colors := requestTerminalColors()
	if m.reportAppearance {
		colors = tea.Sequence(tea.Raw(ansi.SetModeLightDark), colors)
	}
	return tea.Batch(m.load(), m.nextRefresh(), colors)
}

func (m *deck) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.resize(msg.Width, msg.Height)
	case tea.ColorProfileMsg, tea.BackgroundColorMsg, tea.ForegroundColorMsg:
		for _, view := range m.views {
			view.grid, _ = view.grid.Update(msg)
		}
	case uv.DarkColorSchemeEvent, uv.LightColorSchemeEvent:
		return m, m.refreshTerminalColors()
	case tea.FocusMsg:
		return m, tea.Batch(m.refreshTerminalColors(), m.updateInput(msg))
	case tea.BlurMsg:
		return m, m.updateInput(msg)
	case tea.MouseClickMsg:
		if msg.Y == 0 && msg.Button == tea.MouseLeft && m.fits() {
			return m, m.clickTab(msg.X)
		}
		return m, m.updateGrid(msg)
	case tea.MouseMsg:
		return m, m.updateGrid(msg)
	case tea.KeyPressMsg:
		return m, m.handleKey(msg)
	case prActivated:
		return m, m.openPR(msg)
	case refreshTick:
		if m.active.operation == idle && !m.input.Focused() {
			m.active.notice = ""
			return m, tea.Batch(m.load(), m.nextRefresh())
		}
		return m, m.nextRefresh()
	case deckLoaded:
		m.finishRefresh(msg)
	case reviewRequested:
		return m, m.finishReviewRequest(msg)
	case commandFinished:
		return m, m.finishCommand(msg)
	default:
		if m.input.Focused() && m.fits() {
			return m, m.updateInput(msg)
		}
	}
	return m, nil
}

func (m *deck) nextRefresh() tea.Cmd {
	return tea.Tick(m.refreshInterval, func(time.Time) tea.Msg { return refreshTick{} })
}

func (m *deck) limitFor(host string) *github.RateLimit {
	key := auth.NormalizeHostname(host)
	if m.limits[key] == nil {
		m.limits[key] = &github.RateLimit{}
	}
	return m.limits[key]
}

func (m *deck) pausedUntil(v *prView) (time.Time, bool) {
	limit := m.limits[auth.NormalizeHostname(m.hostFor(v))]
	if limit == nil {
		return time.Time{}, false
	}
	return limit.PausedUntil()
}

func (m *deck) load() tea.Cmd {
	v := m.active
	host := m.hostFor(v)
	limit := m.limitFor(host)
	// Adding a PR from the other tab can supersede an in-flight queue refresh.
	v.generation++
	if _, paused := limit.PausedUntil(); paused {
		v.operation = idle
		return nil
	}
	v.operation, v.err = loadingDeck, nil
	generation, unindexed := v.generation, slices.Clone(v.Unindexed)
	return func() tea.Msg {
		results, err := github.Refresh(m.ctx, host, limit, v.repo, unindexed)
		return deckLoaded{view: v, generation: generation, results: results, err: err}
	}
}

func (v *prView) invalidateRefresh() {
	if v.operation == loadingDeck {
		v.generation++
		v.operation, v.loadedAt = idle, time.Time{}
	}
}

func (m *deck) finishRefresh(msg deckLoaded) {
	view := msg.view
	if msg.generation != view.generation {
		return
	}
	view.operation = idle
	view.loadedAt = time.Now()
	if msg.err != nil {
		// A paused host already has a status with its retry time. Keep
		// any command failure that arrived while this refresh was running.
		if _, paused := m.pausedUntil(view); !paused {
			view.err = fmt.Errorf("refresh: %w", msg.err)
		}
		return
	}
	view.Results = msg.results
	view.updateTiles()
}

func requestTerminalColors() tea.Cmd {
	return tea.Batch(tea.RequestBackgroundColor, tea.RequestForegroundColor)
}

func (m *deck) refreshTerminalColors() tea.Cmd {
	for _, view := range m.views {
		view.grid.ClearTerminalColors()
	}
	return requestTerminalColors()
}
