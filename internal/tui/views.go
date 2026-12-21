package tui

import (
	"fmt"
	"strings"
	"time"

	"gh-deck/internal/github"
	"gh-deck/internal/pullrequest"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/alesker/pearls/tiles"
	"github.com/cli/go-gh/v2/pkg/repository"
)

type prView struct {
	title string
	repo  *repository.Repository
	grid  tiles.Model
	github.Results
	operation  operation
	generation uint64
	loadedAt   time.Time
	notice     string
	err        error
}

func newPRView(title string, repo *repository.Repository) *prView {
	grid := tiles.New(tiles.WithAspectRatio(tileHeight, 5.5, 8.5), tiles.WithColumnGap(2), tiles.WithRowGap(1))
	grid.KeyMap.Activate.SetKeys("o")
	grid.KeyMap.Activate.SetHelp("o", "open")
	grid.KeyMap.Next.Unbind()
	grid.KeyMap.Previous.Unbind()
	grid.KeyMap.First.Unbind()
	grid.KeyMap.Last.Unbind()
	return &prView{title: title, repo: repo, grid: grid}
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

type queueCounts struct {
	pending, reviewed, yours, other int
}

func countQueue(prs []pullrequest.PullRequest) queueCounts {
	var counts queueCounts
	for _, pr := range prs {
		switch {
		case pr.ViewerDidAuthor:
			counts.yours++
		case pr.ReviewRequested || pr.ChangedSinceReview:
			counts.pending++
		case !pr.ReviewedAt.IsZero():
			counts.reviewed++
		default:
			counts.other++
		}
	}
	return counts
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
	counts := countQueue(v.PRs)
	summary := fmt.Sprintf("%s  ·  %d to review  ·  %d reviewed  ·  %d yours", m.queueHost, counts.pending, counts.reviewed, counts.yours)
	if counts.other > 0 {
		summary += fmt.Sprintf("  ·  %d other", counts.other)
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
		items[i] = prTile(pr, v.repo != nil, width)
	}
	v.grid.SetItems(items)
}
