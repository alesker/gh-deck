package tui

import (
	"fmt"
	"strconv"
	"time"

	"gh-deck/internal/pullrequest"
)

type prTileItem struct {
	id                   string
	repo, number         string // Only the repository can be shortened.
	title, author        string
	viewerDidAuthor      bool
	createdAt, updatedAt time.Time
	additions, deletions tileText
	threads, comments    tileText
	status               string
	statusState, ci      tileState
	action               tileText
	actionable           bool
	conflict             string
}

type tileText struct {
	full, compact string
}

type tileState uint8

const (
	neutral tileState = iota
	success
	failure
	pending
)

func newPRTileItem(pr pullrequest.PullRequest, currentRepo bool) prTileItem {
	item := prTileItem{
		id: pr.ID, number: fmt.Sprintf("#%d", pr.PrNumber), title: singleLine(pr.Title),
		author: singleLine(pr.Author.Name), viewerDidAuthor: pr.ViewerDidAuthor,
		createdAt: pr.CreatedAt, updatedAt: pr.UpdatedAt,
	}
	if !currentRepo {
		item.repo = pr.RepoName
	}
	if item.author == "" {
		if login := singleLine(pr.Author.Login); login != "" {
			item.author = "@" + login
		}
	}
	if pr.Additions != nil && pr.Deletions != nil {
		if *pr.Additions > 0 {
			item.additions = countText("+", *pr.Additions)
		}
		if *pr.Deletions > 0 {
			item.deletions = countText("−", *pr.Deletions)
		}
	}
	if pr.Threads != nil {
		item.threads = countText("", *pr.Threads)
	}
	if pr.Comments != nil {
		item.comments = countText("", *pr.Comments)
	}
	item.status, item.statusState = reviewStatus(pr)
	item.action, item.actionable = reviewActionText(pr.Actions())
	switch pr.CI {
	case "SUCCESS":
		item.ci = success
	case "FAILURE", "ERROR":
		item.ci = failure
	case "PENDING", "EXPECTED":
		item.ci = pending
	}
	if pr.Conflicts {
		item.conflict = "Conflicts"
	}
	return item
}

func reviewStatus(pr pullrequest.PullRequest) (string, tileState) {
	if pr.Draft {
		return "Work in progress", neutral
	}
	switch pr.ReviewDecision {
	case "APPROVED":
		return "Approved", success
	case "CHANGES_REQUESTED":
		return "Changes requested", failure
	case "REVIEW_REQUIRED":
		return "Needs review", pending
	case "":
		return "Waiting for review", pending
	default:
		return "", neutral
	}
}

func reviewActionText(actions pullrequest.ReviewActions) (tileText, bool) {
	switch actions {
	case pullrequest.MakeChanges | pullrequest.ResolveComments:
		return tileText{full: "Make changes; resolve comments", compact: "Update PR; resolve comments"}, true
	case pullrequest.MakeChanges:
		return tileText{full: "Make changes"}, true
	case pullrequest.ResolveComments:
		return tileText{full: "Resolve comments"}, true
	case pullrequest.AwaitReview:
		return tileText{full: "Awaiting review"}, false
	case pullrequest.ReReview | pullrequest.CheckReplies:
		return tileText{full: "Re-review; check replies"}, true
	case pullrequest.ReReview:
		return tileText{full: "Re-review"}, true
	case pullrequest.Review:
		return tileText{full: "Review"}, true
	case pullrequest.CheckReplies:
		return tileText{full: "Check replies"}, true
	default:
		return tileText{full: "No review action"}, false
	}
}

func countText(prefix string, n int) tileText {
	full := prefix + strconv.Itoa(n)
	compact := full
	switch {
	case n >= 1_000_000_000:
		compact = fmt.Sprintf("%s%dB", prefix, n/1_000_000_000)
	case n >= 1_000_000:
		compact = fmt.Sprintf("%s%dM", prefix, n/1_000_000)
	case n >= 10_000:
		compact = fmt.Sprintf("%s%dk", prefix, n/1_000)
	}
	return tileText{full: full, compact: compact}
}

func relativeAge(t, now time.Time) string {
	age := now.Sub(t)
	switch {
	case t.IsZero():
		return ""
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
