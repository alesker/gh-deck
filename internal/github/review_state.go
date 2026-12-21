package github

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"gh-deck/internal/pullrequest"

	ghapi "github.com/cli/go-gh/v2/pkg/api"
)

func (node *prNode) setReviewState(pr *pullrequest.PullRequest) {
	review := node.ViewerLatestReview
	pr.ReviewDecision = node.ReviewDecision
	pr.ReviewRequested = node.ViewerLatestReviewRequest != nil
	pr.ReviewedAt = review.SubmittedAt

	// A comment or title edit also advances updatedAt. Only compare known commits.
	pr.ChangedSinceReview = !pr.ReviewedAt.IsZero() &&
		review.Commit.OID != "" && node.HeadRefOID != "" &&
		review.Commit.OID != node.HeadRefOID
}

func (index queueIndex) confirmRequest(cached pullrequest.PullRequest, current restPullRequest, login string) (pullrequest.PullRequest, bool) {
	if current.State != "open" {
		delete(index, cached.ID)
		return pullrequest.PullRequest{}, false
	}
	if !slices.ContainsFunc(current.RequestedReviewers, func(user githubUser) bool {
		return strings.EqualFold(user.Login, login)
	}) {
		return pullrequest.PullRequest{}, false
	}
	// The reviewed search can already have full details while the
	// pending search is still catching up with the new request.
	pending, found := index[cached.ID]
	if found {
		pending.ReviewRequested = true
	} else {
		pending = current.asPending(cached)
	}
	index[pending.ID] = pending
	return pending, true
}

const commentFields = `
fragment ThreadCommentsPage on PullRequestReviewCommentConnection {
  pageInfo { hasNextPage endCursor }
  nodes { viewerDidAuthor state publishedAt }
}`

const reviewThreadsQuery = `
query ReviewThreads($ids: [ID!]!, $after: String) {
  nodes(ids: $ids) {
    ... on PullRequest {
      id
      reviewThreads(first: 25, after: $after) {
        pageInfo { hasNextPage endCursor }
        nodes {
          id isResolved
          comments(first: 20) { ...ThreadCommentsPage }
        }
      }
    }
  }
}` + commentFields

const threadCommentsQuery = `
query ThreadComments($id: ID!, $after: String!) {
  node(id: $id) {
    ... on PullRequestReviewThread {
      comments(first: 100, after: $after) { ...ThreadCommentsPage }
    }
  }
}` + commentFields

type reviewComment struct {
	ViewerDidAuthor bool
	State           string
	PublishedAt     time.Time
}

type commentPage struct {
	PageInfo pageInfo
	Nodes    []reviewComment
}

type reviewThread struct {
	ID         string
	IsResolved bool
	Comments   commentPage
}

type threadPage struct {
	PageInfo pageInfo
	Nodes    []reviewThread
}

// Fetch discussion metadata only after the search results have been deduplicated.
func loadReviewFeedback(ctx context.Context, client *ghapi.GraphQLClient, prs []pullrequest.PullRequest) error {
	var candidates []*pullrequest.PullRequest
	for i := range prs {
		pr := &prs[i]
		if pr.Threads != nil && *pr.Threads > 0 && (pr.ViewerDidAuthor || !pr.ReviewedAt.IsZero()) {
			candidates = append(candidates, pr)
		}
	}
	for batch := range slices.Chunk(candidates, 25) {
		ids := make([]string, len(batch))
		for i, pr := range batch {
			ids[i] = pr.ID
		}
		pages, err := fetchThreadPages(ctx, client, ids, nil)
		if err != nil {
			return err
		}
		for i, pr := range batch {
			if err := loadThreads(ctx, client, pr, pages[i]); err != nil {
				return err
			}
		}
	}
	return nil
}

func fetchThreadPages(ctx context.Context, client *ghapi.GraphQLClient, ids []string, after *string) ([]threadPage, error) {
	var data struct {
		Nodes []struct {
			ID            string
			ReviewThreads threadPage
		}
	}
	err := client.DoWithContext(ctx, reviewThreadsQuery, map[string]any{"ids": ids, "after": after}, &data)
	if err != nil {
		return nil, err
	}
	// nodes returns one slot per ID, including null for an inaccessible PR.
	pages := make([]threadPage, len(ids))
	for i, id := range ids {
		if i >= len(data.Nodes) || data.Nodes[i].ID != id {
			return nil, fmt.Errorf("missing review threads for pull request %s", id)
		}
		pages[i] = data.Nodes[i].ReviewThreads
	}
	return pages, nil
}

func loadThreads(ctx context.Context, client *ghapi.GraphQLClient, pr *pullrequest.PullRequest, page threadPage) error {
	pr.HasUnresolvedThreads, pr.HasNewReplies = false, false
	for {
		for _, thread := range page.Nodes {
			// A thread whose opening comment is still a draft needs no action.
			if thread.IsResolved || len(thread.Comments.Nodes) == 0 || thread.Comments.Nodes[0].State != "SUBMITTED" {
				continue
			}
			pr.HasUnresolvedThreads = true
			if pr.ViewerDidAuthor {
				return nil
			}
			replied, err := thread.hasReply(ctx, client, pr.ReviewedAt)
			if err != nil {
				return err
			}
			if replied {
				pr.HasNewReplies = true
				return nil
			}
		}
		if !page.PageInfo.HasNextPage {
			return nil
		}
		pages, err := fetchThreadPages(ctx, client, []string{pr.ID}, page.PageInfo.EndCursor)
		if err != nil {
			return err
		}
		page = pages[0]
	}
}

func (thread reviewThread) hasReply(ctx context.Context, client *ghapi.GraphQLClient, reviewedAt time.Time) (bool, error) {
	// Drafts may be written out of order. Compare publication times across pages.
	var mine, others time.Time
	page := thread.Comments
	for {
		for _, comment := range page.Nodes {
			if comment.State != "SUBMITTED" {
				continue
			}
			if comment.ViewerDidAuthor {
				if comment.PublishedAt.After(mine) {
					mine = comment.PublishedAt
				}
			} else if comment.PublishedAt.After(others) {
				others = comment.PublishedAt
			}
		}
		if !page.PageInfo.HasNextPage {
			return !mine.IsZero() && others.After(mine) && others.After(reviewedAt), nil
		}
		var data struct {
			Node *struct{ Comments commentPage }
		}
		err := client.DoWithContext(ctx, threadCommentsQuery, map[string]any{
			"id": thread.ID, "after": page.PageInfo.EndCursor,
		}, &data)
		if err != nil {
			return false, err
		}
		if data.Node == nil {
			return false, fmt.Errorf("missing review thread %s", thread.ID)
		}
		page = data.Node.Comments
	}
}
