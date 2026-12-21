package github

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"gh-deck/internal/pullrequest"

	ghapi "github.com/cli/go-gh/v2/pkg/api"
)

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

// Keep GraphQL-only details when applying a partial REST response.
func (r restPullRequest) applyTo(pr pullrequest.PullRequest) pullrequest.PullRequest {
	pr.ID, pr.Title, pr.Draft = r.ID, cmp.Or(r.Title, pr.Title), r.Draft
	pr.CreatedAt = cmp.Or(r.CreatedAt, pr.CreatedAt)
	pr.UpdatedAt = cmp.Or(r.UpdatedAt, pr.UpdatedAt)
	pr.Additions = cmp.Or(r.Additions, pr.Additions)
	pr.Deletions = cmp.Or(r.Deletions, pr.Deletions)
	pr.Comments = cmp.Or(r.Comments, pr.Comments)
	if pr.Author.Name == "" && r.User.Login != "" {
		pr.Author = pullrequest.Author(r.User)
	}
	return pr
}

func (r restPullRequest) confirmRequest(queue pullrequest.Queue, cached pullrequest.PullRequest, login string) (pullrequest.PullRequest, bool) {
	current := r.applyTo(cached)
	current.ReviewRequested = slices.ContainsFunc(r.RequestedReviewers, func(user githubUser) bool {
		return strings.EqualFold(user.Login, login)
	})
	return queue.Reconcile(cached.ID, current, r.State == "open")
}

func apiPath(ref pullrequest.Ref) string {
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

func RequestOwnReview(ctx context.Context, ref pullrequest.Ref) (pullrequest.PullRequest, error) {
	options := clientOptions(ref.Host)
	// A 301 or 302 could turn the review POST into a successful GET.
	options.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	client, err := ghapi.NewRESTClient(options)
	if err != nil {
		return pullrequest.PullRequest{}, err
	}

	login, err := currentLogin(ctx, client)
	if err != nil {
		return pullrequest.PullRequest{}, err
	}

	body, err := json.Marshal(struct {
		Reviewers []string `json:"reviewers"`
	}{Reviewers: []string{login}})
	if err != nil {
		return pullrequest.PullRequest{}, err
	}
	var pr restPullRequest
	if err := client.DoWithContext(ctx, http.MethodPost, apiPath(ref)+"/requested_reviewers", bytes.NewReader(body), &pr); err != nil {
		return pullrequest.PullRequest{}, err
	}
	if pr.State != "open" {
		return pullrequest.PullRequest{}, fmt.Errorf("the pull request is no longer open")
	}
	return pr.applyTo(pullrequest.PullRequest{Ref: ref, ReviewRequested: true}), nil
}

// Search may lag behind a successful write. Check missing requests through REST.
func reconcileReviewRequests(ctx context.Context, options ghapi.ClientOptions, queue pullrequest.Queue, unindexed []pullrequest.PullRequest) ([]pullrequest.PullRequest, error) {
	missing := queue.MissingRequests(unindexed)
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
	var awaitingSearch []pullrequest.PullRequest
	for _, pr := range missing {
		var current restPullRequest
		if err := client.DoWithContext(ctx, http.MethodGet, apiPath(pr.Ref), nil, &current); err != nil {
			if httpErr, ok := errors.AsType[*ghapi.HTTPError](err); ok && (httpErr.StatusCode == http.StatusNotFound || httpErr.StatusCode == http.StatusGone) {
				delete(queue, pr.ID)
				continue
			}
			return nil, fmt.Errorf("check review request for %s#%d: %w", pr.RepoName, pr.PrNumber, err)
		}
		if pending, ok := current.confirmRequest(queue, pr, login); ok {
			awaitingSearch = append(awaitingSearch, pending)
		}
	}
	return awaitingSearch, nil
}
