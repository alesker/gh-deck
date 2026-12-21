package tui

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"gh-deck/internal/pullrequest"

	"charm.land/lipgloss/v2"
	"github.com/alesker/pearls/tiles"
	"github.com/clipperhouse/displaywidth"
)

var (
	authorStyle = lipgloss.NewStyle().Foreground(lipgloss.Blue)
	viewerStyle = lipgloss.NewStyle().Foreground(lipgloss.Magenta)
	positive    = lipgloss.NewStyle().Foreground(lipgloss.Green)
	waiting     = lipgloss.NewStyle().Foreground(lipgloss.Yellow)
)

func renderAuthor(pr pullrequest.PullRequest) string {
	style := authorStyle
	if pr.ViewerDidAuthor {
		style = viewerStyle
	}
	if name := singleLine(pr.Author.Name); name != "" {
		return style.Render(name)
	}
	if login := singleLine(pr.Author.Login); login != "" {
		return style.Render("@" + login)
	}
	return ""
}

func prTile(pr pullrequest.PullRequest, currentRepo bool, width int) tiles.Tile {
	number := fmt.Sprintf("#%d", pr.PrNumber)

	// Reserve the corners, padding around the PR label and one border cell.
	room := width - 5
	changes := lineChanges(pr, strconv.Itoa)
	if lipgloss.Width(number+changes) > room {
		changes = lineChanges(pr, compactCount)
	}
	// Clip only the repository name. Drop left label padding as a last resort.
	available := room - lipgloss.Width(number+changes)
	var repo string
	if !currentRepo && available >= lipgloss.Width("…") {
		repo = trim(pr.RepoName, available)
	}
	label := repo + number
	if available >= 0 {
		label = " " + label + " "
	}
	return tiles.Tile{
		ID: pr.ID, Height: tileHeight,
		TopLeft: heading.Render(label), TopRight: changes,
		BottomRight: reviewStatus(pr),
		Content: tiles.ContentFunc(func(inner int) string {
			return prTitle(pr.Title, inner) + "\n" +
				prInfo(pr, inner, time.Now()) + "\n" + prChecks(pr, inner)
		}),
	}
}

func prTitle(title string, width int) string {
	title = singleLine(title)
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

func relativeAge(t, now time.Time) string {
	age := now.Sub(t)
	switch {
	case age >= 24*time.Hour:
		return fmt.Sprintf("%dd", age/(24*time.Hour))
	case age >= time.Hour:
		return fmt.Sprintf("%dh", age/time.Hour)
	case age >= time.Minute:
		return fmt.Sprintf("%dm", age/time.Minute)
	default:
		return "now"
	}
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

func prInfo(pr pullrequest.PullRequest, width int, now time.Time) string {
	const (
		createdIcon = "\uf271" // Calendar plus
		updatedIcon = "\uf1da" // History
	)
	var ages []string
	if !pr.CreatedAt.IsZero() {
		ages = append(ages, createdIcon+" "+relativeAge(pr.CreatedAt, now))
	}
	if !pr.UpdatedAt.IsZero() {
		ages = append(ages, updatedIcon+" "+relativeAge(pr.UpdatedAt, now))
	}
	return detailPair(width, renderAuthor(pr), strings.Join(ages, " · "))
}

func renderReviewActions(actions pullrequest.ReviewActions, width int) string {
	style := waiting.Bold(true)
	switch actions {
	case pullrequest.MakeChanges | pullrequest.ResolveComments:
		const both = "Make changes; resolve comments"
		if lipgloss.Width(both) > width {
			return style.Render("Update PR; resolve comments")
		}
		return style.Render(both)
	case pullrequest.MakeChanges:
		return style.Render("Make changes")
	case pullrequest.ResolveComments:
		return style.Render("Resolve comments")
	case pullrequest.AwaitReview:
		return dim.Render("Awaiting review")
	case pullrequest.ReReview | pullrequest.CheckReplies:
		return style.Render("Re-review; check replies")
	case pullrequest.ReReview:
		return style.Render("Re-review")
	case pullrequest.Review:
		return style.Render("Review")
	case pullrequest.CheckReplies:
		return style.Render("Check replies")
	default:
		return dim.Render("No review action")
	}
}

func discussionCounts(pr pullrequest.PullRequest, format func(int) string) string {
	const (
		threadsIcon  = "\ueb86" // List tree
		commentsIcon = "\uea6b" // Comment
	)
	var counts []string
	if pr.Threads != nil {
		counts = append(counts, threadsIcon+" "+format(*pr.Threads))
	}
	if pr.Comments != nil {
		counts = append(counts, commentsIcon+" "+format(*pr.Comments))
	}
	return strings.Join(counts, " · ")
}

func reviewStatus(pr pullrequest.PullRequest) string {
	if pr.Draft {
		return heading.Render(" Work in progress ")
	}
	switch pr.ReviewDecision {
	case "APPROVED":
		return heading.Foreground(lipgloss.BrightGreen).Render(" Approved ")
	case "CHANGES_REQUESTED":
		return heading.Foreground(lipgloss.BrightRed).Render(" Changes requested ")
	case "REVIEW_REQUIRED":
		return heading.Foreground(lipgloss.BrightYellow).Render(" Needs review ")
	case "":
		return heading.Foreground(lipgloss.BrightYellow).Render(" Waiting for review ")
	default:
		return ""
	}
}

func prChecks(pr pullrequest.PullRequest, width int) string {
	var ci string
	switch pr.CI {
	case "SUCCESS":
		ci = positive.Render("CI ✓")
	case "FAILURE", "ERROR":
		ci = negative.Render("CI ✗")
	case "PENDING", "EXPECTED":
		ci = waiting.Render("CI \uea77") // Codicons sync
	default:
		ci = lipgloss.NewStyle().Foreground(lipgloss.BrightBlack).Render("CI")
	}
	left := ci
	if pr.Conflicts {
		left += " · " + negative.Bold(true).Render("Conflicts")
	}
	counts := discussionCounts(pr, strconv.Itoa)
	fits := func() bool { return lipgloss.Width(left)+1+lipgloss.Width(counts) <= width }
	if !fits() {
		counts = discussionCounts(pr, compactCount)
	}
	if pr.Conflicts && !fits() {
		left = strings.Replace(left, " · ", "·", 1)
		counts = strings.Replace(counts, " · ", "·", 1)
		// Double-width icons and two large counts can still crowd out the warning.
		if !fits() {
			left = ci + " · " + negative.Bold(true).Render("!")
		}
	}
	return renderReviewActions(pr.Actions(), width) + "\n" + detailPair(width, left, counts)
}

func lineChanges(pr pullrequest.PullRequest, format func(int) string) string {
	if pr.Additions == nil || pr.Deletions == nil {
		return ""
	}
	var counts []string
	if *pr.Additions > 0 {
		counts = append(counts, heading.Foreground(lipgloss.BrightGreen).Render("+"+format(*pr.Additions)))
	}
	if *pr.Deletions > 0 {
		counts = append(counts, heading.Foreground(lipgloss.BrightRed).Render("−"+format(*pr.Deletions)))
	}
	if len(counts) == 0 {
		return ""
	}
	return " " + strings.Join(counts, " ") + " "
}

func compactCount(n int) string {
	switch {
	case n >= 1_000_000_000:
		return fmt.Sprintf("%dB", n/1_000_000_000)
	case n >= 1_000_000:
		return fmt.Sprintf("%dM", n/1_000_000)
	case n >= 10_000:
		return fmt.Sprintf("%dk", n/1_000)
	default:
		return strconv.Itoa(n)
	}
}
