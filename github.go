package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	ghapi "github.com/cli/go-gh/v2/pkg/api"
	"github.com/cli/go-gh/v2/pkg/auth"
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

var (
	hostPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9.-]*$`)
	prPath      = regexp.MustCompile(`^/([a-zA-Z0-9_-]+)/([a-zA-Z0-9_.-]+)/pull/([0-9]+)(/|$)`)
)

// These fields are also available to shortcut templates.
type pullRequestRef struct {
	Host     string
	RepoName string
	PrNumber int
	URL      string
}

func parsePullRequestURL(raw string) (pullRequestRef, error) {
	invalid := fmt.Errorf("paste a full pull request URL: https://HOST/OWNER/REPO/pull/NUMBER")
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" || u.User != nil ||
		!hostPattern.MatchString(u.Hostname()) || (u.Port() != "" && u.Port() != "443") {
		return pullRequestRef{}, invalid
	}
	match := prPath.FindStringSubmatch(u.Path)
	if match == nil || match[2] == "." || match[2] == ".." {
		return pullRequestRef{}, invalid
	}
	number, err := strconv.Atoi(match[3])
	if err != nil || number <= 0 {
		return pullRequestRef{}, invalid
	}
	host := u.Hostname()
	repo := match[1] + "/" + match[2]
	return pullRequestRef{
		Host:     host,
		RepoName: repo,
		PrNumber: number,
		URL:      fmt.Sprintf("https://%s/%s/pull/%d", host, repo, number),
	}, nil
}

type pullRequest struct {
	pullRequestRef
	ID                   string
	Title                string
	CreatedAt, UpdatedAt time.Time
	ReviewRequested      bool
	ViewerDidAuthor      bool
	ReviewedAt           time.Time
	ChangedSinceReview   bool
	HasUnresolvedThreads bool
	HasNewReplies        bool
	Author               githubUser
	Draft                bool
	ReviewDecision       string
	CI                   string
	Conflicts            bool
	Threads, Comments    *int
	Additions, Deletions *int // A newly requested PR can lack diff stats until the next search.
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

func (node prNode) pullRequest() (pullRequest, error) {
	ref, err := parsePullRequestURL(node.URL)
	if err != nil {
		return pullRequest{}, fmt.Errorf("GitHub returned an invalid URL for pull request %s", node.ID)
	}
	pr := pullRequest{
		pullRequestRef: ref, ID: node.ID, Title: node.Title,
		CreatedAt: node.CreatedAt, UpdatedAt: node.UpdatedAt,
		Author: node.Author, ViewerDidAuthor: node.ViewerDidAuthor,
		Draft: node.IsDraft, Conflicts: node.Mergeable == "CONFLICTING",
		Additions: node.Additions, Deletions: node.Deletions,
	}
	pr.setReviewState(&node)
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

type deckResults struct {
	prs       []pullRequest
	unindexed []pullRequest
	partial   bool
}

func githubOptions(host string) ghapi.ClientOptions {
	return ghapi.ClientOptions{Host: host, Timeout: 20 * time.Second, LogIgnoreEnv: true}
}

func refreshDeck(ctx context.Context, options ghapi.ClientOptions, limit *rateLimit, repo *repository.Repository, unindexed []pullRequest) (deckResults, error) {
	// Share one keychain lookup across the transport, GraphQL and REST clients.
	if options.AuthToken == "" {
		options.AuthToken, _ = auth.TokenForHost(options.Host)
		if options.AuthToken == "" {
			return deckResults{}, fmt.Errorf("authentication token not found for host %s", options.Host)
		}
	}
	// Use go-gh's transport so the configured GitHub CLI Unix socket still works.
	client, err := ghapi.NewHTTPClient(options)
	if err != nil {
		return deckResults{}, err
	}
	transport := &rateLimitTransport{base: client.Transport, limit: limit}
	options.Transport = transport
	results, err := fetchDeck(ctx, options, repo, unindexed)
	if !transport.headerLimited.Load() {
		limit.finish(err)
	}
	return results, err
}

func fetchDeck(ctx context.Context, options ghapi.ClientOptions, repo *repository.Repository, unindexed []pullRequest) (deckResults, error) {
	client, err := ghapi.NewGraphQLClient(options)
	if err != nil {
		return deckResults{}, err
	}
	var results deckResults
	if repo != nil {
		results, err = fetchRepo(ctx, client, *repo)
	} else {
		results, err = fetchQueue(ctx, client, options, unindexed)
	}
	if err != nil {
		return deckResults{}, err
	}
	if err := loadReviewFeedback(ctx, client, results.prs); err != nil {
		return deckResults{}, fmt.Errorf("load review feedback: %w", err)
	}
	return results, nil
}

type queueIndex map[string]pullRequest

func (index queueIndex) add(nodes []prNode, requested bool) error {
	for _, node := range nodes {
		if node.State != "OPEN" || index[node.ID].ReviewRequested {
			continue
		}
		pr, err := node.pullRequest()
		if err != nil {
			return err
		}
		pr.ReviewRequested = requested
		index[node.ID] = pr
	}
	return nil
}

func fetchQueue(ctx context.Context, client *ghapi.GraphQLClient, options ghapi.ClientOptions, unindexed []pullRequest) (deckResults, error) {
	type searchCursor struct {
		after *string
		seen  int
		done  bool
	}
	var pending, reviewed, involved searchCursor
	var partial bool
	byID := make(queueIndex)
	for !pending.done || !reviewed.done || !involved.done {
		var pages struct{ Pending, Reviewed, Involved prPage }
		err := client.DoWithContext(ctx, deckSearch, map[string]any{
			"pending": !pending.done, "pendingAfter": pending.after,
			"reviewed": !reviewed.done, "reviewedAfter": reviewed.after,
			"involved": !involved.done, "involvedAfter": involved.after,
		}, &pages)
		if err != nil {
			return deckResults{}, err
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
			if err := byID.add(page.Nodes, group.requested); err != nil {
				return deckResults{}, err
			}
			// GitHub caps each search independently, before we remove duplicates.
			cursor.seen += len(page.Nodes)
			atLimit := cursor.seen >= searchResultLimit
			cursor.done = atLimit || !page.PageInfo.HasNextPage
			cursor.after = page.PageInfo.EndCursor
			partial = partial || page.IssueCount > searchResultLimit || (atLimit && page.PageInfo.HasNextPage)
		}
	}

	unindexed, err := reconcileReviewRequests(ctx, options, byID, unindexed)
	if err != nil {
		return deckResults{}, err
	}
	prs := make([]pullRequest, 0, len(byID))
	for _, pr := range byID {
		prs = append(prs, pr)
	}
	sortPullRequests(prs)
	return deckResults{prs: prs, unindexed: unindexed, partial: partial}, nil
}

func fetchRepo(ctx context.Context, client *ghapi.GraphQLClient, repo repository.Repository) (deckResults, error) {
	var results deckResults
	var after *string
	for {
		var data struct {
			Repository *struct{ PullRequests prPage }
		}
		err := client.DoWithContext(ctx, repoQuery, map[string]any{
			"owner": repo.Owner, "name": repo.Name, "after": after,
		}, &data)
		if err != nil {
			return deckResults{}, err
		}
		if data.Repository == nil {
			return deckResults{}, fmt.Errorf("repository %s/%s not found", repo.Owner, repo.Name)
		}
		page := data.Repository.PullRequests
		for _, node := range page.Nodes {
			pr, err := node.pullRequest()
			if err != nil {
				return deckResults{}, err
			}
			results.prs = append(results.prs, pr)
		}
		if !page.PageInfo.HasNextPage {
			return results, nil
		}
		after = page.PageInfo.EndCursor
	}
}

func sortPullRequests(prs []pullRequest) {
	slices.SortFunc(prs, func(a, b pullRequest) int {
		if a.ReviewRequested != b.ReviewRequested {
			if a.ReviewRequested {
				return -1
			}
			return 1
		}
		return cmp.Or(b.UpdatedAt.Compare(a.UpdatedAt), cmp.Compare(a.URL, b.URL))
	})
}

type githubUser struct {
	Login string `json:"login"`
	Name  string `json:"name"`
}

type restPullRequest struct {
	ID                 string       `json:"node_id"`
	Title              string       `json:"title"`
	State              string       `json:"state"`
	CreatedAt          time.Time    `json:"created_at"`
	UpdatedAt          time.Time    `json:"updated_at"`
	User               githubUser   `json:"user"`
	Draft              bool         `json:"draft"`
	Additions          *int         `json:"additions"`
	Deletions          *int         `json:"deletions"`
	Comments           *int         `json:"comments"`
	RequestedReviewers []githubUser `json:"requested_reviewers"`
}

// Apply REST data to the cached PR without losing GraphQL-only details
// while the review request is still absent from search.
func (r restPullRequest) asPending(pr pullRequest) pullRequest {
	pr.ID, pr.Title, pr.Draft = r.ID, cmp.Or(r.Title, pr.Title), r.Draft
	pr.ReviewRequested = true
	pr.CreatedAt = cmp.Or(r.CreatedAt, pr.CreatedAt)
	pr.UpdatedAt = cmp.Or(r.UpdatedAt, pr.UpdatedAt)
	pr.Additions = cmp.Or(r.Additions, pr.Additions)
	pr.Deletions = cmp.Or(r.Deletions, pr.Deletions)
	pr.Comments = cmp.Or(r.Comments, pr.Comments)
	if pr.Author.Name == "" && r.User.Login != "" {
		pr.Author = r.User
	}
	return pr
}

func (ref pullRequestRef) apiPath() string {
	return fmt.Sprintf("repos/%s/pulls/%d", ref.RepoName, ref.PrNumber)
}

func currentLogin(ctx context.Context, client *ghapi.RESTClient) (string, error) {
	var viewer githubUser
	if err := client.DoWithContext(ctx, http.MethodGet, "user", nil, &viewer); err != nil {
		return "", fmt.Errorf("get your login: %w", err)
	}
	if viewer.Login == "" {
		return "", fmt.Errorf("GitHub did not return your login")
	}
	return viewer.Login, nil
}

func requestOwnReview(ctx context.Context, ref pullRequestRef) (pullRequest, error) {
	options := githubOptions(ref.Host)
	// A 301 or 302 could turn the review POST into a successful GET.
	options.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	client, err := ghapi.NewRESTClient(options)
	if err != nil {
		return pullRequest{}, err
	}

	login, err := currentLogin(ctx, client)
	if err != nil {
		return pullRequest{}, err
	}

	body, err := json.Marshal(struct {
		Reviewers []string `json:"reviewers"`
	}{Reviewers: []string{login}})
	if err != nil {
		return pullRequest{}, err
	}
	var pr restPullRequest
	if err := client.DoWithContext(ctx, http.MethodPost, ref.apiPath()+"/requested_reviewers", bytes.NewReader(body), &pr); err != nil {
		return pullRequest{}, err
	}
	if pr.State != "open" {
		return pullRequest{}, fmt.Errorf("the pull request is no longer open")
	}
	return pr.asPending(pullRequest{pullRequestRef: ref}), nil
}

// Search may lag behind a successful write. While a request is missing from
// search, keep it only if the PR still directly lists the current user.
func reconcileReviewRequests(ctx context.Context, options ghapi.ClientOptions, indexed queueIndex, unindexed []pullRequest) ([]pullRequest, error) {
	var missing []pullRequest
	for _, pr := range unindexed {
		if !indexed[pr.ID].ReviewRequested {
			missing = append(missing, pr)
		}
	}
	if len(missing) == 0 {
		return nil, nil
	}

	client, err := ghapi.NewRESTClient(options)
	if err != nil {
		return nil, err
	}
	login, err := currentLogin(ctx, client)
	if err != nil {
		return nil, err
	}
	var awaitingSearch []pullRequest
	for _, pr := range missing {
		var current restPullRequest
		if err := client.DoWithContext(ctx, http.MethodGet, pr.apiPath(), nil, &current); err != nil {
			if httpErr, ok := errors.AsType[*ghapi.HTTPError](err); ok && (httpErr.StatusCode == http.StatusNotFound || httpErr.StatusCode == http.StatusGone) {
				delete(indexed, pr.ID)
				continue
			}
			return nil, fmt.Errorf("check review request for %s#%d: %w", pr.RepoName, pr.PrNumber, err)
		}
		if pending, ok := indexed.confirmRequest(pr, current, login); ok {
			awaitingSearch = append(awaitingSearch, pending)
		}
	}
	return awaitingSearch, nil
}
