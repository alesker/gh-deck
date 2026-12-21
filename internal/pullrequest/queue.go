package pullrequest

import (
	"cmp"
	"slices"
)

// Results holds a snapshot of either the current repository or the review queue.
type Results struct {
	PRs []PullRequest
	// Review requests made locally that haven't appeared in search yet.
	Unindexed []PullRequest
	Partial   bool
}

// Queue combines the pending, reviewed and involved searches by PR ID.
type Queue map[string]PullRequest

// A direct request takes precedence over all later hits for the same PR.
func (q Queue) AcceptsSearchResult(id string) bool {
	return !q[id].ReviewRequested
}

func (q Queue) MissingRequests(unindexed []PullRequest) []PullRequest {
	var missing []PullRequest
	for _, pr := range unindexed {
		if !q[pr.ID].ReviewRequested {
			missing = append(missing, pr)
		}
	}
	return missing
}

// Reconcile keeps other involvement when a request is withdrawn. A closed
// PR must disappear even if it is still in the search results.
func (q Queue) Reconcile(id string, current PullRequest, open bool) (PullRequest, bool) {
	if !open {
		delete(q, id)
		return PullRequest{}, false
	}
	if !current.ReviewRequested {
		return PullRequest{}, false
	}
	// Another search can have fresh details before the pending search catches up.
	if fresh, found := q[id]; found {
		fresh.ReviewRequested = true
		current = fresh
	}
	q[current.ID] = current
	return current, true
}

func (q Queue) Sorted() []PullRequest {
	prs := make([]PullRequest, 0, len(q))
	for _, pr := range q {
		prs = append(prs, pr)
	}
	sortQueue(prs)
	return prs
}

func sortQueue(prs []PullRequest) {
	slices.SortFunc(prs, func(a, b PullRequest) int {
		if a.ReviewRequested != b.ReviewRequested {
			if a.ReviewRequested {
				return -1
			}
			return 1
		}
		return cmp.Or(b.UpdatedAt.Compare(a.UpdatedAt), cmp.Compare(a.URL, b.URL))
	})
}

func (r *Results) MarkRequested(id string) (PullRequest, bool) {
	for i := range r.PRs {
		if r.PRs[i].ID == id {
			r.PRs[i].ReviewRequested = true
			return r.PRs[i], true
		}
	}
	return PullRequest{}, false
}

func (r *Results) AddRequest(pr PullRequest) {
	r.Unindexed = upsert(r.Unindexed, pr)
	r.PRs = upsert(r.PRs, pr)
	sortQueue(r.PRs)
}

func upsert(prs []PullRequest, pr PullRequest) []PullRequest {
	for i := range prs {
		if prs[i].ID == pr.ID {
			prs[i] = pr
			return prs
		}
	}
	return append(prs, pr)
}

type QueueCounts struct {
	Pending, Reviewed, Yours, Other int
}

func (r Results) Counts() QueueCounts {
	var counts QueueCounts
	for _, pr := range r.PRs {
		switch {
		case pr.ViewerDidAuthor:
			counts.Yours++
		case pr.ReviewRequested || pr.ChangedSinceReview:
			counts.Pending++
		case !pr.ReviewedAt.IsZero():
			counts.Reviewed++
		default:
			counts.Other++
		}
	}
	return counts
}
