package tui

import (
	"errors"
	"net/http"
	"strconv"
	"testing"
	"testing/synctest"
	"time"

	"gh-deck/internal/github"
	"gh-deck/internal/pullrequest"

	ghapi "github.com/cli/go-gh/v2/pkg/api"
	"github.com/cli/go-gh/v2/pkg/repository"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestDeck(t *testing.T) {
	RegisterFailHandler(Fail)
	Describe("Queue composition", describeQueue)
	Describe("Review requests", describeReviewRequests)
	Describe("Refresh policy", func() { describeRefreshPolicy(t) })
	RunSpecs(t, "Deck")
}

func describeQueue() {
	reviewed := time.Unix(1, 0)
	DescribeTable("counts each PR in one category", func(pr pullrequest.PullRequest, want queueCounts) {
		Expect(countQueue([]pullrequest.PullRequest{pr})).To(Equal(want))
	},
		Entry("your own PR takes priority over review history", pullrequest.PullRequest{ViewerDidAuthor: true, ReviewedAt: reviewed}, queueCounts{yours: 1}),
		Entry("a direct request is pending", pullrequest.PullRequest{ReviewRequested: true}, queueCounts{pending: 1}),
		Entry("a changed head is pending", pullrequest.PullRequest{ReviewedAt: reviewed, ChangedSinceReview: true}, queueCounts{pending: 1}),
		Entry("a reply alone stays reviewed", pullrequest.PullRequest{ReviewedAt: reviewed, HasNewReplies: true}, queueCounts{reviewed: 1}),
		Entry("other involvement", pullrequest.PullRequest{}, queueCounts{other: 1}),
	)
}

func describeReviewRequests() {
	cached := pullrequest.PullRequest{
		Ref: pullrequest.Ref{Host: "github.com", RepoName: "org/api", PrNumber: 1},
		ID:  "pr", Title: "Original", CI: "SUCCESS", ReviewedAt: time.Unix(1, 0),
	}
	unindexed := cached
	unindexed.ReviewRequested = true
	request := pullrequest.PullRequest{Ref: cached.Ref, ID: cached.ID, Title: "Revised", ReviewRequested: true}

	deckWithPR := func() (*deck, *prView) {
		repo := &repository.Repository{Host: "github.com", Owner: "org", Name: "api"}
		m := newDeck(GinkgoT().Context(), repo.Host, repo, DefaultConfig())
		m.active.PRs = []pullrequest.PullRequest{cached}
		m.active.loadedAt = time.Now()
		return m, m.active
	}

	It("updates both views and ignores a repository refresh that predates the request", func() {
		m, current := deckWithPR()
		m.load()
		stale := deckLoaded{view: current, generation: current.generation, results: github.Results{PRs: []pullrequest.PullRequest{cached}}}
		m.switchView(m.queue)
		m.Update(deckLoaded{view: m.queue, generation: m.queue.generation})
		m.Update(reviewRequested{pr: request})
		m.Update(stale)

		want := cached
		want.ReviewRequested = true
		Expect(current.PRs).To(Equal([]pullrequest.PullRequest{want}))
		Expect(m.queue.PRs).To(Equal(current.PRs))
		Expect(m.queue.Unindexed).To(Equal(current.PRs))
	})

	It("replaces the old host's queue while keeping the checkout on its original host", func() {
		m, current := deckWithPR()
		m.queue.PRs, m.queue.Unindexed = []pullrequest.PullRequest{unindexed}, []pullrequest.PullRequest{unindexed}
		incoming := pullrequest.PullRequest{
			Ref: pullrequest.Ref{Host: "git.example.com", RepoName: "org/api", PrNumber: 1},
			ID:  "other", ReviewRequested: true,
		}
		m.Update(reviewRequested{pr: incoming})

		Expect(m.queueHost).To(Equal(incoming.Host))
		Expect(m.queue.PRs).To(Equal([]pullrequest.PullRequest{incoming}))
		Expect(m.queue.Unindexed).To(Equal([]pullrequest.PullRequest{incoming}))
		Expect(m.hostFor(current)).To(Equal("github.com"))
	})

	It("leaves the queue and cached PR unchanged when GitHub refuses a request", func() {
		m, current := deckWithPR()
		pending := pullrequest.PullRequest{ID: "pending", ReviewRequested: true}
		m.queue.PRs, m.queue.Unindexed = []pullrequest.PullRequest{pending, cached}, []pullrequest.PullRequest{pending}
		current.operation = requestingReview
		refused := errors.New("review refused")
		m.Update(reviewRequested{err: refused})

		Expect(current.operation).To(Equal(idle))
		Expect(current.err).To(MatchError(refused))
		Expect(current.PRs).To(Equal([]pullrequest.PullRequest{cached}))
		Expect(m.queue.PRs).To(Equal([]pullrequest.PullRequest{pending, cached}))
		Expect(m.queue.Unindexed).To(Equal([]pullrequest.PullRequest{pending}))
	})
}

func describeRefreshPolicy(t *testing.T) {
	var m *deck
	var current *prView
	BeforeEach(func() {
		m = newDeck(GinkgoT().Context(), "github.com", &repository.Repository{Host: "github.com"}, Config{RefreshInterval: 15 * time.Second})
		current = m.active
	})

	It("refreshes a view on return only once its data is stale", func() {
		synctest.Test(t, func(*testing.T) {
			defer GinkgoRecover()
			current.loadedAt = time.Now()
			m.switchView(m.queue)
			Expect(m.queue.operation).To(Equal(loadingDeck))
			m.Update(deckLoaded{view: m.queue, generation: m.queue.generation})
			synctest.Sleep(14 * time.Second)
			m.switchView(current)
			Expect(current.operation).To(Equal(idle))
			synctest.Sleep(time.Second)
			m.switchView(m.queue)
			Expect(m.queue.operation).To(Equal(loadingDeck))
			Expect(current.operation).To(Equal(idle))
		})
	})

	It("skips automatic refresh during a review request or while entering a PR", func() {
		current.operation = requestingReview
		m.Update(refreshTick{})
		Expect(current.operation).To(Equal(requestingReview))
		current.operation = idle
		m.input.Focus()
		m.Update(refreshTick{})
		Expect(current.operation).To(Equal(idle))
	})

	It("lets an in-flight refresh complete on its original view without starting another", func() {
		m.load()
		result := github.Results{PRs: []pullrequest.PullRequest{{ID: "pr"}}}
		update := deckLoaded{view: current, generation: current.generation, results: result}
		m.Update(refreshTick{})
		m.switchView(m.queue)
		m.Update(update)
		Expect(current.Results).To(Equal(result))
		Expect(current.operation).To(Equal(idle))
		Expect(m.queue.operation).To(Equal(loadingDeck))
		Expect(m.queue.PRs).To(BeEmpty())
	})

	It("keeps cached results and reports a failed refresh", func() {
		pr := pullrequest.PullRequest{ID: "pr", HasNewReplies: true}
		current.Results = github.Results{PRs: []pullrequest.PullRequest{pr}, Partial: true}
		m.load()
		offline := errors.New("offline")
		m.Update(deckLoaded{view: current, generation: current.generation, err: offline})
		Expect(current.operation).To(Equal(idle))
		Expect(current.err).To(MatchError(offline))
		Expect(current.PRs).To(Equal([]pullrequest.PullRequest{pr}))
		Expect(current.Partial).To(BeTrue())
	})

	DescribeTable("pauses both views on the same host", func(retryAfter string, resetAfter, wait time.Duration) {
		synctest.Test(t, func(*testing.T) {
			defer GinkgoRecover()
			headers := make(http.Header)
			headers.Set("Retry-After", retryAfter)
			headers.Set("X-RateLimit-Remaining", "0")
			headers.Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(resetAfter).Unix(), 10))
			m.limitFor("github.com").Finish(&ghapi.HTTPError{StatusCode: http.StatusTooManyRequests, Headers: headers})
			m.load()
			Expect(current.operation).To(Equal(idle))
			m.switchView(m.queue)
			Expect(m.queue.operation).To(Equal(idle))
			synctest.Sleep(wait - time.Second)
			m.switchView(current)
			Expect(current.operation).To(Equal(idle))
			synctest.Sleep(time.Second)
			m.switchView(m.queue)
			Expect(m.queue.operation).To(Equal(loadingDeck))
		})
	},
		Entry("until the later quota reset", "30", 90*time.Second, 90*time.Second),
		Entry("until the longer retry delay expires", "120", 30*time.Second, 2*time.Minute),
	)
}
