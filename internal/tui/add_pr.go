package tui

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"gh-deck/internal/github"
	"gh-deck/internal/pullrequest"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/alesker/pearls/tiles"
	"github.com/charmbracelet/x/ansi"
	"github.com/cli/go-gh/v2/pkg/auth"
)

type reviewRequested struct {
	pr  pullrequest.PullRequest
	err error
}

func newPRInput() textinput.Model {
	input := textinput.New()
	input.Prompt = "❯ "
	styles := input.Styles()
	styles.Focused.Prompt = heading.Foreground(lipgloss.Cyan)
	styles.Focused.Placeholder = dim
	styles.Cursor.Color = lipgloss.Cyan
	input.SetStyles(styles)
	return input
}

func (m *deck) beginAddPR() tea.Cmd {
	m.active.notice, m.active.err = "", nil
	m.input.SetValue("")
	m.active.grid.Blur()
	return m.input.Focus()
}

func (m *deck) cancelAddPR() {
	m.input.Blur()
	m.active.grid.Focus()
	m.active.err = nil
}

func (m *deck) addPRWidth() int { return min(76, m.width-2) }

func (m *deck) resizeInput() {
	// Reserve the tile's border and padding plus one cell for the cursor.
	m.input.SetWidth(max(1, m.addPRWidth()-4-lipgloss.Width(m.input.Prompt)-1))
	// SetWidth alone doesn't reflow a scrolled Bubbles input.
	pos := m.input.Position()
	m.input.CursorEnd()
	m.input.SetCursor(pos)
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

func (m *deck) finishReviewRequest(msg reviewRequested) tea.Cmd {
	m.active.operation = idle
	if msg.err != nil {
		m.active.err = fmt.Errorf("request review: %w", msg.err)
		m.active.grid.Blur()
		return m.input.Focus()
	}
	m.focusView(m.queue)
	queue := m.queue
	pr := msg.pr
	queue.err = nil
	queue.notice = fmt.Sprintf("Review requested: %s#%d", pr.RepoName, pr.PrNumber)
	if !strings.EqualFold(m.queueHost, pr.Host) {
		m.queueHost = pr.Host
		queue.Results = pullrequest.Results{}
	}
	queue.AddRequest(m.markReviewRequested(pr))
	queue.updateTiles()
	queue.grid.Select(pr.ID)
	return m.load()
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
			v.invalidateRefresh()
		}
		cached, found := v.MarkRequested(pr.ID)
		if !found {
			continue
		}
		if loadedAt.After(latest) {
			pr, latest = cached, loadedAt
		}
		if v.repo != nil {
			v.updateTiles()
		}
	}
	return pr
}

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
