package main

type reviewActions uint8

const (
	reviewPR reviewActions = 1 << iota
	reReviewPR
	checkReplies
	makeChanges
	resolveComments
	awaitReview
)

func (pr pullRequest) actions() reviewActions {
	var actions reviewActions
	if pr.ViewerDidAuthor {
		if pr.ReviewDecision == "CHANGES_REQUESTED" {
			actions |= makeChanges
		}
		if pr.HasUnresolvedThreads {
			actions |= resolveComments
		}
		if actions == 0 && pr.ReviewDecision == "REVIEW_REQUIRED" {
			return awaitReview
		}
		return actions
	}

	if pr.ChangedSinceReview || (pr.ReviewRequested && !pr.ReviewedAt.IsZero()) {
		actions = reReviewPR
	} else if pr.ReviewRequested {
		return reviewPR
	}
	if pr.HasNewReplies {
		actions |= checkReplies
	}
	return actions
}
