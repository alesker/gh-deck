package github

import (
	"context"
	"fmt"
	"slices"
	"time"

	"gh-deck/internal/pullrequest"

	ghapi "github.com/cli/go-gh/v2/pkg/api"
)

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
		if pr.NeedsFeedback() {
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
			activity := pullrequest.Thread{
				Resolved:         thread.IsResolved,
				OpeningSubmitted: len(thread.Comments.Nodes) > 0 && thread.Comments.Nodes[0].State == "SUBMITTED",
			}
			if activity.Unresolved() && !pr.ViewerDidAuthor {
				if err := thread.loadComments(ctx, client, &activity); err != nil {
					return err
				}
			}
			if pr.RecordThread(activity) {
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

func (thread reviewThread) loadComments(ctx context.Context, client *ghapi.GraphQLClient, activity *pullrequest.Thread) error {
	page := thread.Comments
	for {
		for _, comment := range page.Nodes {
			if comment.State == "SUBMITTED" {
				activity.AddComment(comment.ViewerDidAuthor, comment.PublishedAt)
			}
		}
		if !page.PageInfo.HasNextPage {
			return nil
		}
		var data struct {
			Node *struct{ Comments commentPage }
		}
		err := client.DoWithContext(ctx, threadCommentsQuery, map[string]any{
			"id": thread.ID, "after": page.PageInfo.EndCursor,
		}, &data)
		if err != nil {
			return err
		}
		if data.Node == nil {
			return fmt.Errorf("missing review thread %s", thread.ID)
		}
		page = data.Node.Comments
	}
}
