package tui

import (
	"fmt"
	"strings"
	"time"
	"unicode"

	"gh-deck/internal/pullrequest"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/alesker/pearls/tiles"
	"github.com/charmbracelet/x/ansi"
	"github.com/cli/go-gh/v2/pkg/repository"
)

const headerRows = 2 // Tabs and summary.

var (
	heading  = lipgloss.NewStyle().Bold(true)
	dim      = lipgloss.NewStyle().Faint(true)
	negative = lipgloss.NewStyle().Foreground(lipgloss.Red)
)

type operation uint8

const (
	idle operation = iota
	loadingDeck
	requestingReview
)

type prView struct {
	title string
	repo  *repository.Repository
	grid  tiles.Model
	pullrequest.Results
	operation  operation
	generation uint64
	loadedAt   time.Time
	notice     string
	err        error
}

func newPRView(title string, repo *repository.Repository) *prView {
	grid := tiles.New(tiles.WithAspectRatio(tileHeight, 5.5, 8.5), tiles.WithColumnGap(2), tiles.WithRowGap(1))
	configureGridKeys(&grid.KeyMap)
	return &prView{title: title, repo: repo, grid: grid}
}

func (m *deck) hostFor(v *prView) string {
	if repo := v.repo; repo != nil {
		return repo.Host
	}
	return m.queueHost
}

func (m *deck) focusView(v *prView) {
	m.active.grid.Blur()
	m.active = v
	v.grid.Focus()
}

func (m *deck) switchView(v *prView) tea.Cmd {
	if v == m.active || m.input.Focused() || m.active.operation == requestingReview {
		return nil
	}
	m.focusView(v)
	if v.operation == idle && time.Since(v.loadedAt) >= m.refreshInterval {
		return m.load()
	}
	return nil
}

func (m *deck) clickTab(x int) tea.Cmd {
	for _, v := range m.views {
		width := lipgloss.Width(m.tabLabel(v))
		if x > 0 && x <= width {
			return m.switchView(v)
		}
		x -= width + 1
	}
	return nil
}

type prActivated struct {
	view *prView
	id   string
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

func (v *prView) selected() (pullrequest.PullRequest, bool) {
	if len(v.PRs) == 0 {
		return pullrequest.PullRequest{}, false
	}
	return v.PRs[v.grid.Cursor()], true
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

func (m *deck) resize(width, height int) {
	m.width, m.height = width, height
	m.resizeInput()
	var gridWidth, gridHeight int
	top := headerRows
	if m.fits() {
		// Give spare rows to the status line, then the header gap, then the grid.
		spare := m.height - m.minHeight()
		if spare >= 2 {
			top++
		}
		gridWidth, gridHeight = m.width, tileHeight+max(0, spare-2)
	}
	for _, view := range m.views {
		view.grid.Origin.Y = top
		view.resize(gridWidth, gridHeight)
	}
}

func (v *prView) resize(width, height int) {
	// Deck reserves room for the PR number and line counts in the border.
	oldWidth := v.grid.Measure(v.grid.Width()).TileWidth
	v.grid.SetSize(width, height)
	if v.grid.Measure(width).TileWidth != oldWidth {
		v.updateTiles()
	}
}

func (v *prView) updateTiles() {
	width := v.grid.Measure(v.grid.Width()).TileWidth
	items := make([]tiles.Tile, len(v.PRs))
	for i, pr := range v.PRs {
		item := newPRTileItem(pr, v.repo != nil)
		items[i] = prTile(item, width)
	}
	v.grid.SetItems(items)
}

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
	until, paused := m.pausedUntil(v)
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
	status := v.statusLine(m.width)
	if paused && v.operation == idle && v.err == nil {
		status = negative.Render(" Rate limited until " + until.Format(time.TimeOnly))
	}
	hint := dim.Render(trim(m.controls(), m.width))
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

func (m *deck) tabLabel(v *prView) string {
	if v == m.active {
		return heading.Foreground(lipgloss.Cyan).Render("[" + v.title + "]")
	}
	return dim.Render(" " + v.title + " ")
}

func (m *deck) tabBar() string {
	if len(m.views) == 1 {
		title := " " + m.active.title
		if m.active.Partial {
			title += "  ·  Partial results"
		}
		return heading.Render(title)
	}
	var bar strings.Builder
	for _, v := range m.views {
		bar.WriteByte(' ')
		bar.WriteString(m.tabLabel(v))
	}
	return bar.String()
}

func (m *deck) summary() string {
	v := m.active
	if repo := v.repo; repo != nil {
		drafts := 0
		for _, pr := range v.PRs {
			if pr.Draft {
				drafts++
			}
		}
		label := "drafts"
		if drafts == 1 {
			label = "draft"
		}
		return fmt.Sprintf("%s/%s/%s  ·  %d open  ·  %d %s", repo.Host, singleLine(repo.Owner), singleLine(repo.Name), len(v.PRs), drafts, label)
	}
	counts := v.Counts()
	summary := fmt.Sprintf("%s  ·  %d to review  ·  %d reviewed  ·  %d yours", m.queueHost, counts.Pending, counts.Reviewed, counts.Yours)
	if counts.Other > 0 {
		summary += fmt.Sprintf("  ·  %d other", counts.Other)
	}
	if v.Partial && len(m.views) > 1 {
		summary = "Partial results  ·  " + summary
	}
	return summary
}

func (v *prView) statusLine(width int) string {
	if v.err != nil {
		return negative.Render(trim(" "+singleLine(v.err.Error()), width))
	}
	switch v.operation {
	case requestingReview:
		return " Requesting your review…"
	case loadingDeck:
		return " Refreshing pull requests…"
	default:
		if v.notice == "" {
			return ""
		}
		return trim(" "+v.notice, width)
	}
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
