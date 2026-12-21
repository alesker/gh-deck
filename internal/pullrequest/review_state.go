package pullrequest

import "time"

func (pr *PullRequest) SetLatestReview(submittedAt time.Time, reviewedCommit, head string) {
	pr.ReviewedAt = submittedAt
	// A comment or title edit also advances updatedAt. Only compare known commits.
	pr.ChangedSinceReview = !submittedAt.IsZero() && reviewedCommit != "" && head != "" && reviewedCommit != head
}

func (pr PullRequest) NeedsFeedback() bool {
	return pr.Threads != nil && *pr.Threads > 0 && (pr.ViewerDidAuthor || !pr.ReviewedAt.IsZero())
}

// Thread tracks published activity across all comment pages in one discussion.
type Thread struct {
	Resolved, OpeningSubmitted bool
	mine, others               time.Time
}

func (t Thread) Unresolved() bool {
	return !t.Resolved && t.OpeningSubmitted
}

func (t *Thread) AddComment(viewerDidAuthor bool, publishedAt time.Time) {
	// Drafts may be written out of order. Compare publication times across pages.
	latest := &t.others
	if viewerDidAuthor {
		latest = &t.mine
	}
	if publishedAt.After(*latest) {
		*latest = publishedAt
	}
}

// RecordThread reports whether further threads can be skipped.
func (pr *PullRequest) RecordThread(t Thread) bool {
	if !t.Unresolved() {
		return false
	}
	pr.HasUnresolvedThreads = true
	if pr.ViewerDidAuthor {
		return true
	}
	pr.HasNewReplies = !t.mine.IsZero() && t.others.After(t.mine) && t.others.After(pr.ReviewedAt)
	return pr.HasNewReplies
}
