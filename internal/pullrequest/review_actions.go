package pullrequest

type ReviewActions uint8

const (
	Review ReviewActions = 1 << iota
	ReReview
	CheckReplies
	MakeChanges
	ResolveComments
	AwaitReview
)

func (pr PullRequest) Actions() ReviewActions {
	var actions ReviewActions
	if pr.ViewerDidAuthor {
		if pr.ReviewDecision == "CHANGES_REQUESTED" {
			actions |= MakeChanges
		}
		if pr.HasUnresolvedThreads {
			actions |= ResolveComments
		}
		if actions == 0 && pr.ReviewDecision == "REVIEW_REQUIRED" {
			return AwaitReview
		}
		return actions
	}

	if pr.ChangedSinceReview || (pr.ReviewRequested && !pr.ReviewedAt.IsZero()) {
		actions = ReReview
	} else if pr.ReviewRequested {
		return Review
	}
	if pr.HasNewReplies {
		actions |= CheckReplies
	}
	return actions
}
