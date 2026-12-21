package tui

import (
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/alesker/pearls/tiles"
	"github.com/clipperhouse/displaywidth"
)

const tileHeight = 7

var (
	authorStyle = lipgloss.NewStyle().Foreground(lipgloss.Blue)
	viewerStyle = lipgloss.NewStyle().Foreground(lipgloss.Magenta)
	positive    = lipgloss.NewStyle().Foreground(lipgloss.Green)
	waiting     = lipgloss.NewStyle().Foreground(lipgloss.Yellow)
)

func prTile(item prTileItem, width int) tiles.Tile {
	// Reserve the corners, padding around the PR label and one border cell.
	room := width - 5 - lipgloss.Width(item.number)
	changes := lineChanges(item.additions.full, item.deletions.full)
	if lipgloss.Width(changes) > room {
		changes = lineChanges(item.additions.compact, item.deletions.compact)
	}
	// Clip only the repository name. Drop left label padding as a last resort.
	available := room - lipgloss.Width(changes)
	left := item.number
	if available >= lipgloss.Width("…") {
		left = trim(item.repo, available) + left
	}
	if available >= 0 {
		left = " " + left + " "
	}
	return tiles.Tile{
		ID: item.id, Height: tileHeight,
		TopLeft: heading.Render(left), TopRight: changes,
		BottomRight: renderStatus(item),
		Content: tiles.ContentFunc(func(inner int) string {
			return prTitle(item.title, inner) + "\n" +
				prInfo(item, inner, time.Now()) + "\n" +
				renderAction(item, inner) + "\n" + prChecks(item, inner)
		}),
	}
}

func prTitle(title string, width int) string {
	// Match Pearls' cell widths, including keycaps that start with an ASCII digit.
	cells := displaywidth.Options{EastAsianWidth: lipgloss.Width("…") == 2}

	// Prefer a word boundary, but split long words at a whole grapheme.
	var end, wordEnd, used int
	g := cells.StringGraphemes(title)
	for g.Next() {
		used += g.Width()
		if used > width {
			if wordEnd > 0 && g.Value() != " " {
				end = wordEnd
			}
			break
		}
		end += len(g.Value())
		if g.Value() == " " || g.Value() == "-" {
			wordEnd = end
		}
	}
	first, second := strings.TrimSpace(title[:end]), strings.TrimSpace(title[end:])
	return first + "\n" + cells.TruncateString(second, width, "…")
}

// The right column is a single dim group, including separators between values.
func detailPair(width int, left, right string) string {
	cells := displaywidth.Options{ControlSequences: true, EastAsianWidth: lipgloss.Width("…") == 2}
	if right == "" {
		return cells.TruncateString(left, width, "…")
	}
	room := width - cells.String(right)
	left = cells.TruncateString(left, room-1, "…")
	return left + strings.Repeat(" ", room-cells.String(left)) + dim.Render(right)
}

func prInfo(item prTileItem, width int, now time.Time) string {
	const (
		createdIcon = "\uf271" // Calendar plus
		updatedIcon = "\uf1da" // History
	)
	var ages []string
	if created := relativeAge(item.createdAt, now); created != "" {
		ages = append(ages, createdIcon+" "+created)
	}
	if updated := relativeAge(item.updatedAt, now); updated != "" {
		ages = append(ages, updatedIcon+" "+updated)
	}
	style := authorStyle
	if item.viewerDidAuthor {
		style = viewerStyle
	}
	return detailPair(width, style.Render(item.author), strings.Join(ages, " · "))
}

func renderAction(item prTileItem, width int) string {
	text := item.action.full
	if item.action.compact != "" && lipgloss.Width(text) > width {
		text = item.action.compact
	}
	if item.actionable {
		return waiting.Bold(true).Render(text)
	}
	return dim.Render(text)
}

func discussionCounts(threads, comments string) string {
	const (
		threadsIcon  = "\ueb86" // List tree
		commentsIcon = "\uea6b" // Comment
	)
	var counts []string
	if threads != "" {
		counts = append(counts, threadsIcon+" "+threads)
	}
	if comments != "" {
		counts = append(counts, commentsIcon+" "+comments)
	}
	return strings.Join(counts, " · ")
}

func renderStatus(item prTileItem) string {
	if item.status == "" {
		return ""
	}
	style := heading
	switch item.statusState {
	case success:
		style = style.Foreground(lipgloss.BrightGreen)
	case failure:
		style = style.Foreground(lipgloss.BrightRed)
	case pending:
		style = style.Foreground(lipgloss.BrightYellow)
	}
	return style.Render(" " + item.status + " ")
}

func prChecks(item prTileItem, width int) string {
	var ci string
	switch item.ci {
	case success:
		ci = positive.Render("CI ✓")
	case failure:
		ci = negative.Render("CI ✗")
	case pending:
		ci = waiting.Render("CI \uea77") // Codicons sync
	default:
		ci = lipgloss.NewStyle().Foreground(lipgloss.BrightBlack).Render("CI")
	}
	left := ci
	if item.conflict != "" {
		left += " · " + negative.Bold(true).Render(item.conflict)
	}
	counts := discussionCounts(item.threads.full, item.comments.full)
	fits := func() bool { return lipgloss.Width(left)+1+lipgloss.Width(counts) <= width }
	if !fits() {
		counts = discussionCounts(item.threads.compact, item.comments.compact)
	}
	if item.conflict != "" && !fits() {
		left = strings.Replace(left, " · ", "·", 1)
		counts = strings.Replace(counts, " · ", "·", 1)
		// Double-width icons and two large counts can still crowd out the warning.
		if !fits() {
			left = ci + " · " + negative.Bold(true).Render("!")
		}
	}
	return detailPair(width, left, counts)
}

func lineChanges(added, deleted string) string {
	var counts []string
	if added != "" {
		counts = append(counts, heading.Foreground(lipgloss.BrightGreen).Render(added))
	}
	if deleted != "" {
		counts = append(counts, heading.Foreground(lipgloss.BrightRed).Render(deleted))
	}
	if len(counts) == 0 {
		return ""
	}
	return " " + strings.Join(counts, " ") + " "
}
