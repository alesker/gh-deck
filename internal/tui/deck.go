package tui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"
	"unicode"

	"gh-deck/internal/github"
	"gh-deck/internal/pullrequest"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/alesker/pearls/tiles"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/term"
	"github.com/cli/go-gh/v2/pkg/auth"
	"github.com/cli/go-gh/v2/pkg/repository"
)

const (
	headerRows = 2 // Tabs and summary.
	tileHeight = 7
)

type operation uint8

const (
	idle operation = iota
	loadingDeck
	requestingReview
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
	input := textinput.New()
	input.Prompt = "❯ "
	styles := input.Styles()
	styles.Focused.Prompt = heading.Foreground(lipgloss.Cyan)
	styles.Focused.Placeholder = dim
	styles.Cursor.Color = lipgloss.Cyan
	input.SetStyles(styles)

	m := &deck{
		ctx: ctx, queueHost: host, input: input,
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

type deckLoaded struct {
	view       *prView
	generation uint64
	results    github.Results
	err        error
}

type reviewRequested struct {
	pr  pullrequest.PullRequest
	err error
}

type prActivated struct {
	view *prView
	id   string
}

type commandFinished struct {
	view *prView
	name string
	err  error
}

type refreshTick struct{}

func (m *deck) nextRefresh() tea.Cmd {
	return tea.Tick(m.refreshInterval, func(time.Time) tea.Msg { return refreshTick{} })
}

func (m *deck) hostFor(v *prView) string {
	if repo := v.repo; repo != nil {
		return repo.Host
	}
	return m.queueHost
}

func (m *deck) limitFor(host string) *github.RateLimit {
	key := auth.NormalizeHostname(host)
	if m.limits[key] == nil {
		m.limits[key] = &github.RateLimit{}
	}
	return m.limits[key]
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

func (m *deck) Init() tea.Cmd {
	colors := requestTerminalColors()
	if m.reportAppearance {
		colors = tea.Sequence(tea.Raw(ansi.SetModeLightDark), colors)
	}
	return tea.Batch(m.load(), m.nextRefresh(), colors)
}

func (m *deck) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	v := m.active
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		// Reserve the tile's border and padding plus one cell for the cursor.
		m.input.SetWidth(max(1, m.addPRWidth()-4-lipgloss.Width(m.input.Prompt)-1))
		// SetWidth alone doesn't reflow a scrolled Bubbles input.
		pos := m.input.Position()
		m.input.CursorEnd()
		m.input.SetCursor(pos)
		var width, height int
		top := headerRows
		if m.fits() {
			// Give spare rows to the status line, then the header gap, then the grid.
			spare := m.height - m.minHeight()
			if spare >= 2 {
				top++
			}
			width, height = m.width, tileHeight+max(0, spare-2)
		}
		for _, view := range m.views {
			view.grid.Origin.Y = top
			view.resize(width, height)
		}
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
		for _, pr := range msg.view.PRs {
			if pr.ID == msg.id {
				return m, m.runCommand(msg.view, pr.Host, "Open on GitHub", "gh", "pr", "view", "--web", "--", pr.URL)
			}
		}
	case refreshTick:
		if v.operation == idle && !m.input.Focused() {
			v.notice = ""
			return m, tea.Batch(m.load(), m.nextRefresh())
		}
		return m, m.nextRefresh()
	case deckLoaded:
		view := msg.view
		if msg.generation != view.generation {
			return m, nil
		}
		view.operation = idle
		view.loadedAt = time.Now()
		if msg.err != nil {
			// A paused host already has a status with its retry time. Keep
			// any command failure that arrived while this refresh was running.
			if _, paused := m.limitFor(m.hostFor(view)).PausedUntil(); !paused {
				view.err = fmt.Errorf("refresh: %w", msg.err)
			}
		} else {
			view.Results = msg.results
			view.updateTiles()
		}
	case reviewRequested:
		v.operation = idle
		if msg.err != nil {
			v.err = fmt.Errorf("request review: %w", msg.err)
			v.grid.Blur()
			return m, m.input.Focus()
		}
		m.focusView(m.queue)
		queue := m.queue
		pr := msg.pr
		queue.err = nil
		queue.notice = fmt.Sprintf("Review requested: %s#%d", pr.RepoName, pr.PrNumber)
		if !strings.EqualFold(m.queueHost, pr.Host) {
			m.queueHost = pr.Host
			queue.Results = github.Results{}
		}
		pr = m.markReviewRequested(pr)
		queue.Unindexed = upsertPR(queue.Unindexed, pr)
		queue.PRs = upsertPR(queue.PRs, pr)
		github.SortPullRequests(queue.PRs)
		queue.updateTiles()
		queue.grid.Select(pr.ID)
		return m, m.load()
	case commandFinished:
		if msg.err != nil {
			msg.view.err = fmt.Errorf("%s: %w", msg.name, msg.err)
		}
		if m.reportAppearance {
			// The palette may have changed while the child owned the terminal.
			return m, tea.Sequence(tea.Raw(ansi.SetModeLightDark), m.refreshTerminalColors())
		}
	default:
		if m.input.Focused() && m.fits() {
			return m, m.updateInput(msg)
		}
	}
	return m, nil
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

func (m *deck) handleKey(msg tea.KeyPressMsg) tea.Cmd {
	v := m.active
	key := msg.String()
	if key == "ctrl+c" || (key == "q" && !m.input.Focused()) {
		return tea.Quit
	}
	if key == "esc" && m.input.Focused() {
		m.input.Blur()
		v.grid.Focus()
		v.err = nil
		return nil
	}
	if !m.fits() {
		return nil
	}
	if m.input.Focused() {
		if key == "enter" {
			return m.submitURL()
		}
		return m.updateInput(msg)
	}

	pr, selected := m.selected()
	for _, binding := range m.shortcuts {
		if key != binding.Key {
			continue
		}
		if selected {
			return m.runShortcut(binding, pr.Ref)
		}
		return nil
	}
	switch key {
	case "tab", "shift+tab":
		step := 1
		if key == "shift+tab" {
			step = -1
		}
		next := (slices.Index(m.views, v) + step + len(m.views)) % len(m.views)
		return m.switchView(m.views[next])
	case "r":
		if v.operation == idle {
			v.notice, v.err = "", nil
			return m.load()
		}
	case "a":
		if v.operation == idle {
			v.notice, v.err = "", nil
			m.input.SetValue("")
			v.grid.Blur()
			return m.input.Focus()
		}
	default:
		return m.updateGrid(msg)
	}
	return nil
}

func (m *deck) updateGrid(msg tea.Msg) tea.Cmd {
	v := m.active
	var cmd tea.Cmd
	v.grid, cmd = v.grid.Update(msg)
	if cmd == nil {
		return nil
	}
	// The user can switch tabs before Bubble Tea delivers the activation.
	return func() tea.Msg {
		result := cmd()
		if activation, ok := result.(tiles.ActivateMsg); ok {
			return prActivated{view: v, id: activation.ID}
		}
		return result
	}
}

func (m *deck) updateInput(msg tea.Msg) tea.Cmd {
	previous := m.input.Value()
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	if m.active.err != nil && m.input.Value() != previous {
		m.active.err = nil
	}
	return cmd
}

func (m *deck) submitURL() tea.Cmd {
	v := m.active
	ref, err := pullrequest.ParseURL(m.input.Value())
	if err != nil {
		v.err = err
		return nil
	}
	if !strings.EqualFold(ref.Host, m.hostFor(v)) && !slices.ContainsFunc(auth.KnownHosts(), func(host string) bool {
		return strings.EqualFold(host, ref.Host)
	}) {
		v.err = fmt.Errorf("%s is not a configured GitHub CLI host", ref.Host)
		return nil
	}

	m.input.Blur()
	v.grid.Focus()
	v.operation, v.err = requestingReview, nil
	limit := m.limitFor(ref.Host)
	return func() tea.Msg {
		pr, err := github.RequestOwnReview(m.ctx, ref)
		if err != nil {
			limit.Finish(err)
		}
		return reviewRequested{pr: pr, err: err}
	}
}

func (m *deck) runShortcut(binding shortcut, ref pullrequest.Ref) tea.Cmd {
	var command strings.Builder
	if err := binding.script.Execute(&command, ref); err != nil {
		m.active.err = fmt.Errorf("%s: %w", binding.Name, err)
		return nil
	}
	return m.runCommand(m.active, ref.Host, binding.Name, "sh", "-c", command.String())
}

func (m *deck) runCommand(v *prView, host, name, program string, args ...string) tea.Cmd {
	v.err = nil
	cmd := exec.CommandContext(m.ctx, program, args...)
	cmd.Env = append(os.Environ(), "GH_HOST="+host)
	run := tea.ExecProcess(cmd, func(err error) tea.Msg { return commandFinished{view: v, name: name, err: err} })
	if m.reportAppearance {
		// Stop appearance reports before handing the terminal to the child.
		return tea.Sequence(tea.Raw(ansi.ResetModeLightDark), run)
	}
	return run
}

func (m *deck) selected() (pullrequest.PullRequest, bool) {
	v := m.active
	if len(v.PRs) == 0 {
		return pullrequest.PullRequest{}, false
	}
	return v.PRs[v.grid.Cursor()], true
}

// The request response lacks review history, checks and threads. Keep the
// most recently loaded details and mark the request in both cached views.
func (m *deck) markReviewRequested(pr pullrequest.PullRequest) pullrequest.PullRequest {
	var latest time.Time
	for _, v := range m.views {
		loadedAt := v.loadedAt
		if repo := v.repo; repo != nil {
			if !strings.EqualFold(repo.Host, pr.Host) || !strings.EqualFold(repo.Owner+"/"+repo.Name, pr.RepoName) {
				continue
			}
			// A refresh started before the request can still be in flight.
			if v.operation == loadingDeck {
				v.generation++
				v.operation, v.loadedAt = idle, time.Time{}
			}
		}
		index := slices.IndexFunc(v.PRs, func(item pullrequest.PullRequest) bool { return item.ID == pr.ID })
		if index < 0 {
			continue
		}
		v.PRs[index].ReviewRequested = true
		if loadedAt.After(latest) {
			pr, latest = v.PRs[index], loadedAt
		}
		if v.repo != nil {
			v.updateTiles()
		}
	}
	return pr
}

func upsertPR(prs []pullrequest.PullRequest, pr pullrequest.PullRequest) []pullrequest.PullRequest {
	if index := slices.IndexFunc(prs, func(item pullrequest.PullRequest) bool { return item.ID == pr.ID }); index >= 0 {
		prs[index] = pr
		return prs
	}
	return append(prs, pr)
}

func (m *deck) minHeight() int {
	rows := headerRows + tileHeight + 1 // Controls share their row with status at minimum height.
	if len(m.shortcuts) > 0 {
		rows++
	}
	return rows
}

func (m *deck) fits() bool {
	return m.width >= 32 && m.height >= m.minHeight()
}

var (
	heading  = lipgloss.NewStyle().Bold(true)
	dim      = lipgloss.NewStyle().Faint(true)
	negative = lipgloss.NewStyle().Foreground(lipgloss.Red)
)

func (m *deck) View() tea.View {
	view := tea.NewView(m.render())
	view.AltScreen = true
	view.MouseMode = tea.MouseModeCellMotion
	view.ReportFocus = m.reportAppearance
	return view
}

func (m *deck) render() string {
	if !m.fits() {
		return trim("Enlarge the terminal to view PRs.", m.width)
	}

	v := m.active
	lines := []string{m.tabBar(), dim.Render(trim(" "+m.summary(), m.width))}
	if v.grid.Origin.Y > len(lines) {
		lines = append(lines, "")
	}
	grid := v.grid.View()
	if m.input.Focused() {
		return m.addPRView(strings.Join(append(lines, grid), "\n"))
	}
	until, paused := m.limitFor(m.hostFor(v)).PausedUntil()
	if len(v.PRs) == 0 && v.operation == idle && v.err == nil && !paused {
		message := " No open pull requests on deck."
		if v.repo != nil {
			message = " No open pull requests here."
		}
		grid = dim.Render(message)
	}
	lines = append(lines, strings.Split(grid, "\n")...)
	for len(lines) < v.grid.Origin.Y+v.grid.Height() {
		lines = append(lines, "")
	}
	controls := " a Add PR  ·  o Open  ·  r Refresh  ·  q Quit"
	if len(m.views) > 1 {
		controls = " Tab Views  · " + controls
	}
	status := v.statusLine(m.width)
	if paused && v.operation == idle && v.err == nil {
		status = negative.Render(" Rate limited until " + until.Format(time.TimeOnly))
	}
	hint := dim.Render(trim(controls, m.width))
	if m.height > m.minHeight() {
		lines = append(lines, status)
	} else if status != "" {
		hint = status
	}
	if len(m.shortcuts) > 0 {
		hints := make([]string, 0, len(m.shortcuts))
		for _, binding := range m.shortcuts {
			hints = append(hints, singleLine(binding.Key+" "+binding.Name))
		}
		lines = append(lines, dim.Render(trim(" "+strings.Join(hints, "  ·  "), m.width)))
	}
	lines = append(lines, hint)
	return strings.Join(lines, "\n")
}

func (m *deck) addPRWidth() int { return min(76, m.width-2) }

func (m *deck) addPRView(background string) string {
	panel := tiles.Tile{TopLeft: heading.Render(" Add PR "), BorderColor: lipgloss.Cyan, Content: tiles.ContentFunc(m.addPRContent)}
	if m.active.err != nil {
		panel.BorderColor = lipgloss.BrightRed
	}
	frame := lipgloss.NewStyle().Padding(1).Render(panel.Render(m.addPRWidth()))
	dialog := lipgloss.NewLayer(frame)
	dialog.X((m.width - dialog.Width()) / 2).Y((m.height - dialog.Height()) / 2).Z(1)
	layers := lipgloss.NewCompositor(lipgloss.NewLayer(dim.Render(ansi.Strip(background))), dialog)
	return lipgloss.NewCanvas(m.width, m.height).Compose(layers).Render()
}

func (m *deck) addPRContent(width int) string {
	input := m.input
	input.Placeholder = "https://" + m.hostFor(m.active) + "/owner/repo/pull/123"
	if lipgloss.Width(input.Placeholder) > input.Width() {
		input.Placeholder = "Paste a PR URL"
	}
	action := "Request review"
	if width < 33 {
		action = "Submit"
	}
	hints := heading.Render("Enter") + dim.Render(" "+action+"   ") + heading.Render("Esc") + dim.Render(" Cancel")
	var feedback string
	if m.active.err != nil {
		feedback = negative.Render(trim(singleLine(m.active.err.Error()), width))
	}
	return input.View() + "\n" + feedback + "\n" + hints
}

func trim(s string, width int) string {
	return ansi.Truncate(s, width, "…")
}

func singleLine(s string) string {
	return strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && !unicode.IsSpace(r) {
			return -1
		}
		return r
	}, ansi.Strip(s))), " ")
}
