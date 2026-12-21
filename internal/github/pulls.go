package github

import (
	"context"
	"fmt"
	"time"

	"gh-deck/internal/pullrequest"

	ghapi "github.com/cli/go-gh/v2/pkg/api"
	"github.com/cli/go-gh/v2/pkg/repository"
)

const searchResultLimit = 1000

const prFields = `
fragment PRFields on PullRequest {
  id title url state createdAt updatedAt isDraft
  author { login ... on User { name } }
  viewerDidAuthor headRefOid
  viewerLatestReview { submittedAt commit { oid } }
  additions deletions reviewDecision mergeable
  comments { totalCount }
  reviewThreads { totalCount }
  commits(last: 1) { nodes { commit { statusCheckRollup { state } } } }
}`

const deckSearch = `
query Deck($pending: Boolean!, $pendingAfter: String,
           $reviewed: Boolean!, $reviewedAfter: String,
           $involved: Boolean!, $involvedAfter: String) {
  pending: search(type: ISSUE, query: "is:pr is:open archived:false user-review-requested:@me sort:updated-desc",
                  first: 100, after: $pendingAfter) @include(if: $pending) {
    ...DeckPage
  }
  reviewed: search(type: ISSUE, query: "is:pr is:open archived:false reviewed-by:@me sort:updated-desc",
                   first: 100, after: $reviewedAfter) @include(if: $reviewed) {
    ...DeckPage
  }
  involved: search(type: ISSUE, query: "is:pr is:open archived:false involves:@me sort:updated-desc",
                   first: 100, after: $involvedAfter) @include(if: $involved) {
    ...DeckPage
  }
}
fragment DeckPage on SearchResultItemConnection {
  issueCount
  pageInfo { hasNextPage endCursor }
  nodes { ...PRFields }
}` + prFields

const repoQuery = `
query CurrentRepo($owner: String!, $name: String!, $after: String) {
  repository(owner: $owner, name: $name) {
    pullRequests(states: [OPEN], orderBy: {field: UPDATED_AT, direction: DESC}, first: 100, after: $after) {
      pageInfo { hasNextPage endCursor }
      nodes { ...PRFields viewerLatestReviewRequest { id } }
    }
  }
}` + prFields

type githubUser struct {
	Login string `json:"login"`
	Name  string `json:"name"`
}

type prNode struct {
	ID, Title, URL, State     string
	CreatedAt, UpdatedAt      time.Time
	Author                    githubUser
	IsDraft                   bool
	ViewerDidAuthor           bool
	HeadRefOID                string
	ViewerLatestReviewRequest *struct{ ID string }
	ViewerLatestReview        struct {
		SubmittedAt time.Time
		Commit      struct{ OID string }
	}
	ReviewDecision, Mergeable string
	Additions, Deletions      *int
	Comments, ReviewThreads   *struct{ TotalCount int }
	Commits                   struct {
		Nodes []struct {
			Commit struct {
				StatusCheckRollup struct{ State string }
			}
		}
	}
}

func (node prNode) pullRequest() (pullrequest.PullRequest, error) {
	ref, err := pullrequest.ParseURL(node.URL)
	if err != nil {
		return pullrequest.PullRequest{}, fmt.Errorf("GitHub returned an invalid URL for pull request %s", node.ID)
	}
	pr := pullrequest.PullRequest{
		Ref: ref, ID: node.ID, Title: node.Title,
		CreatedAt: node.CreatedAt, UpdatedAt: node.UpdatedAt,
		Author: pullrequest.Author(node.Author), ViewerDidAuthor: node.ViewerDidAuthor,
		Draft: node.IsDraft, Conflicts: node.Mergeable == "CONFLICTING",
		Additions: node.Additions, Deletions: node.Deletions,
		ReviewDecision: node.ReviewDecision, ReviewRequested: node.ViewerLatestReviewRequest != nil,
	}
	review := node.ViewerLatestReview
	pr.SetLatestReview(review.SubmittedAt, review.Commit.OID, node.HeadRefOID)
	if node.ReviewThreads != nil {
		pr.Threads = &node.ReviewThreads.TotalCount
	}
	if node.Comments != nil {
		pr.Comments = &node.Comments.TotalCount
	}
	if len(node.Commits.Nodes) > 0 {
		pr.CI = node.Commits.Nodes[0].Commit.StatusCheckRollup.State
	}
	return pr, nil
}

type pageInfo struct {
	HasNextPage bool
	EndCursor   *string
}

type prPage struct {
	IssueCount int
	Nodes      []prNode
	PageInfo   pageInfo
}

func fetchDeck(ctx context.Context, options ghapi.ClientOptions, repo *repository.Repository, unindexed []pullrequest.PullRequest) (pullrequest.Results, error) {
	client, err := ghapi.NewGraphQLClient(options)
	if err != nil {
		return pullrequest.Results{}, err
	}
	var results pullrequest.Results
	if repo != nil {
		results, err = fetchRepo(ctx, client, *repo)
	} else {
		results, err = fetchQueue(ctx, client, options, unindexed)
	}
	if err != nil {
		return pullrequest.Results{}, err
	}
	if err := loadReviewFeedback(ctx, client, results.PRs); err != nil {
		return pullrequest.Results{}, fmt.Errorf("load review feedback: %w", err)
	}
	return results, nil
}

func addSearchResults(queue pullrequest.Queue, nodes []prNode, requested bool) error {
	for _, node := range nodes {
		if node.State != "OPEN" || !queue.AcceptsSearchResult(node.ID) {
			continue
		}
		pr, err := node.pullRequest()
		if err != nil {
			return err
		}
		pr.ReviewRequested = requested
		queue[pr.ID] = pr
	}
	return nil
}

func fetchQueue(ctx context.Context, client *ghapi.GraphQLClient, options ghapi.ClientOptions, unindexed []pullrequest.PullRequest) (pullrequest.Results, error) {
	type searchCursor struct {
		after *string
		seen  int
		done  bool
	}
	var pending, reviewed, involved searchCursor
	var partial bool
	queue := make(pullrequest.Queue)
	for !pending.done || !reviewed.done || !involved.done {
		var pages struct{ Pending, Reviewed, Involved prPage }
		err := client.DoWithContext(ctx, deckSearch, map[string]any{
			"pending": !pending.done, "pendingAfter": pending.after,
			"reviewed": !reviewed.done, "reviewedAfter": reviewed.after,
			"involved": !involved.done, "involvedAfter": involved.after,
		}, &pages)
		if err != nil {
			return pullrequest.Results{}, err
		}
		for _, group := range []struct {
			page      prPage
			cursor    *searchCursor
			requested bool
		}{
			{pages.Pending, &pending, true},
			{pages.Reviewed, &reviewed, false},
			{pages.Involved, &involved, false},
		} {
			page, cursor := group.page, group.cursor
			if err := addSearchResults(queue, page.Nodes, group.requested); err != nil {
				return pullrequest.Results{}, err
			}
			// GitHub caps each search independently, before we remove duplicates.
			cursor.seen += len(page.Nodes)
			atLimit := cursor.seen >= searchResultLimit
			cursor.done = atLimit || !page.PageInfo.HasNextPage
			cursor.after = page.PageInfo.EndCursor
			partial = partial || page.IssueCount > searchResultLimit || (atLimit && page.PageInfo.HasNextPage)
		}
	}

	unindexed, err := reconcileReviewRequests(ctx, options, queue, unindexed)
	if err != nil {
		return pullrequest.Results{}, err
	}
	return pullrequest.Results{PRs: queue.Sorted(), Unindexed: unindexed, Partial: partial}, nil
}

func fetchRepo(ctx context.Context, client *ghapi.GraphQLClient, repo repository.Repository) (pullrequest.Results, error) {
	var results pullrequest.Results
	var after *string
	for {
		var data struct {
			Repository *struct{ PullRequests prPage }
		}
		err := client.DoWithContext(ctx, repoQuery, map[string]any{
			"owner": repo.Owner, "name": repo.Name, "after": after,
		}, &data)
		if err != nil {
			return pullrequest.Results{}, err
		}
		if data.Repository == nil {
			return pullrequest.Results{}, fmt.Errorf("repository %s/%s not found", repo.Owner, repo.Name)
		}
		page := data.Repository.PullRequests
		for _, node := range page.Nodes {
			pr, err := node.pullRequest()
			if err != nil {
				return pullrequest.Results{}, err
			}
			results.PRs = append(results.PRs, pr)
		}
		if !page.PageInfo.HasNextPage {
			return results, nil
		}
		after = page.PageInfo.EndCursor
	}
}
