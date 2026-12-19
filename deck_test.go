package main

import (
	"errors"
	"net/http"
	"strconv"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cli/go-gh/v2/pkg/repository"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestDeck(t *testing.T) {
	RegisterFailHandler(Fail)
	Describe("Queue composition", describeQueue)
	Describe("Review actions", describeReviewActions)
	Describe("Review requests", describeReviewRequests)
	Describe("Refresh policy", func() { describeRefreshPolicy(t) })
	RunSpecs(t, "Deck")
}

func describeQueue() {
	It("includes open drafts across repositories and excludes closed and merged PRs", func() {
		index := queueIndex{}
		Expect(index.add([]prNode{
			{ID: "mine", State: "OPEN", URL: "https://github.com/org/api/pull/1", ViewerDidAuthor: true},
			{ID: "draft", State: "OPEN", URL: "https://github.com/org/site/pull/1", IsDraft: true},
			{ID: "closed", State: "CLOSED", URL: "https://github.com/org/api/pull/2"},
			{ID: "merged", State: "MERGED", URL: "https://github.com/org/api/pull/3"},
		}, false)).To(Succeed())

		Expect(index).To(HaveLen(2))
		Expect(index["mine"].ViewerDidAuthor).To(BeTrue())
		Expect(index["draft"].Draft).To(BeTrue())
		Expect(index["draft"].ReviewRequested).To(BeFalse())
	})

	It("keeps a direct request once regardless of which search finds it first", func() {
		a := prNode{ID: "a", State: "OPEN", URL: "https://github.com/org/api/pull/1"}
		b := prNode{ID: "b", State: "OPEN", URL: "https://github.com/org/api/pull/2"}
		index := queueIndex{}
		Expect(index.add([]prNode{a}, false)).To(Succeed())
		Expect(index.add([]prNode{a, b}, true)).To(Succeed())
		Expect(index.add([]prNode{b}, false)).To(Succeed())

		Expect(index).To(HaveLen(2))
		Expect(index["a"].ReviewRequested).To(BeTrue())
		Expect(index["b"].ReviewRequested).To(BeTrue())
	})

	It("puts direct requests first and sorts each group by latest update", func() {
		first := pullRequest{ID: "first", ReviewRequested: true, UpdatedAt: time.Unix(2, 0)}
		second := pullRequest{ID: "second", ReviewRequested: true, UpdatedAt: time.Unix(1, 0)}
		third := pullRequest{ID: "third", UpdatedAt: time.Unix(4, 0)}
		last := pullRequest{ID: "last", UpdatedAt: time.Unix(3, 0)}
		prs := []pullRequest{last, second, third, first}
		sortPullRequests(prs)
		Expect(prs).To(Equal([]pullRequest{first, second, third, last}))
	})

	reviewed := time.Unix(1, 0)
	DescribeTable("counts each PR in one category", func(pr pullRequest, want queueCounts) {
		Expect(countQueue([]pullRequest{pr})).To(Equal(want))
	},
		Entry("your own PR takes priority over review history", pullRequest{ViewerDidAuthor: true, ReviewedAt: reviewed}, queueCounts{yours: 1}),
		Entry("a direct request is pending", pullRequest{ReviewRequested: true}, queueCounts{pending: 1}),
		Entry("a changed head is pending", pullRequest{ReviewedAt: reviewed, ChangedSinceReview: true}, queueCounts{pending: 1}),
		Entry("a reply alone stays reviewed", pullRequest{ReviewedAt: reviewed, HasNewReplies: true}, queueCounts{reviewed: 1}),
		Entry("other involvement", pullRequest{}, queueCounts{other: 1}),
	)
}

func describeReviewActions() {
	reviewedAt := time.Unix(10, 0)
	It("distinguishes the first review request from a repeat request", func() {
		pr := pullRequest{ReviewRequested: true}
		Expect(pr.actions()).To(Equal(reviewPR))
		pr.ReviewedAt = reviewedAt
		Expect(pr.actions()).To(Equal(reReviewPR))
	})

	DescribeTable("compares the head with the last submitted review", func(submitted time.Time, commit string, want reviewActions) {
		node := prNode{URL: "https://github.com/org/api/pull/1", HeadRefOID: "head", UpdatedAt: reviewedAt.Add(time.Hour)}
		node.ViewerLatestReview.SubmittedAt = submitted
		node.ViewerLatestReview.Commit.OID = commit
		pr, err := node.pullRequest()
		Expect(err).NotTo(HaveOccurred())
		Expect(pr.actions()).To(Equal(want))
	},
		Entry("a new commit requires re-review", reviewedAt, "old", reReviewPR),
		Entry("a title edit does not require re-review", reviewedAt, "head", reviewActions(0)),
		Entry("a pending review does not count", time.Time{}, "old", reviewActions(0)),
		Entry("an unknown reviewed commit is not evidence of a change", reviewedAt, "", reviewActions(0)),
	)

	mine := reviewComment{State: "SUBMITTED", ViewerDidAuthor: true, PublishedAt: reviewedAt}
	reply := reviewComment{State: "SUBMITTED", PublishedAt: reviewedAt.Add(time.Hour)}
	answer := reviewComment{State: "SUBMITTED", ViewerDidAuthor: true, PublishedAt: reviewedAt.Add(2 * time.Hour)}
	draft := reviewComment{State: "PENDING", ViewerDidAuthor: true}
	thread := func(comments ...reviewComment) reviewThread {
		return reviewThread{Comments: commentPage{Nodes: comments}}
	}
	open := thread(mine, reply)
	resolved := open
	resolved.IsResolved = true

	It("tracks requested changes and open comments independently on your PR", func(ctx SpecContext) {
		pr := pullRequest{ViewerDidAuthor: true, ReviewDecision: "CHANGES_REQUESTED"}
		Expect(pr.loadThreads(ctx, nil, threadPage{Nodes: []reviewThread{open}})).To(Succeed())
		Expect(pr.actions()).To(Equal(makeChanges | resolveComments))
		pr.ReviewDecision = "REVIEW_REQUIRED"
		Expect(pr.actions()).To(Equal(resolveComments))
		Expect(pr.loadThreads(ctx, nil, threadPage{Nodes: []reviewThread{resolved, thread(draft)}})).To(Succeed())
		Expect(pr.actions()).To(Equal(awaitReview))
		pr.ReviewDecision = "CHANGES_REQUESTED"
		Expect(pr.actions()).To(Equal(makeChanges))
	})

	reviewed := pullRequest{ReviewedAt: reviewedAt}
	DescribeTable("checks for replies in discussions you joined", func(ctx SpecContext, pr pullRequest, discussion reviewThread, want reviewActions) {
		Expect(pr.loadThreads(ctx, nil, threadPage{Nodes: []reviewThread{discussion}})).To(Succeed())
		Expect(pr.actions()).To(Equal(want))
	},
		Entry("a draft answer leaves a reply outstanding", reviewed, thread(mine, reply, draft), checkReplies),
		Entry("a changed head also needs re-review", pullRequest{ReviewedAt: reviewedAt, ChangedSinceReview: true}, open, reReviewPR|checkReplies),
		Entry("your later answer clears the reminder even out of order", reviewed, thread(mine, answer, reply), reviewActions(0)),
		Entry("another review clears the reminder", pullRequest{ReviewedAt: answer.PublishedAt}, open, reviewActions(0)),
		Entry("resolving the thread clears the reminder", reviewed, resolved, reviewActions(0)),
		Entry("draft participation does not count", reviewed, thread(reply, draft), reviewActions(0)),
	)
}

func describeReviewRequests() {
	cached := pullRequest{
		pullRequestRef: pullRequestRef{Host: "github.com", RepoName: "org/api", PrNumber: 1},
		ID:             "pr", Title: "Original", CI: "SUCCESS", ReviewedAt: time.Unix(1, 0),
	}
	unindexed := cached
	unindexed.ReviewRequested = true
	request := restPullRequest{
		ID: cached.ID, State: "open", Title: "Revised",
		RequestedReviewers: []githubUser{{Login: "Me"}},
	}

	It("keeps a confirmed request while search lags without losing review history", func() {
		index := queueIndex{}
		pending, ok := index.confirmRequest(unindexed, request, "me")
		Expect(ok).To(BeTrue())
		want := unindexed
		want.Title = request.Title
		Expect(pending).To(Equal(want))
		Expect(index[cached.ID]).To(Equal(want))
	})

	It("prefers fresh details already returned by another search", func() {
		fresh := cached
		fresh.Title, fresh.CI = "Updated", "PENDING"
		index := queueIndex{fresh.ID: fresh}
		pending, ok := index.confirmRequest(unindexed, request, "me")
		Expect(ok).To(BeTrue())
		fresh.ReviewRequested = true
		Expect(pending).To(Equal(fresh))
		Expect(index[cached.ID]).To(Equal(fresh))
	})

	It("drops a withdrawn request but keeps other involvement until the PR closes", func() {
		index := queueIndex{cached.ID: cached}
		_, ok := index.confirmRequest(unindexed, request, "someone-else")
		Expect(ok).To(BeFalse())
		Expect(index[cached.ID]).To(Equal(cached))

		closed := request
		closed.State = "closed"
		_, ok = index.confirmRequest(unindexed, closed, "me")
		Expect(ok).To(BeFalse())
		Expect(index).To(BeEmpty())
	})

	deckWithPR := func() (*deck, *prView) {
		repo := &repository.Repository{Host: "github.com", Owner: "org", Name: "api"}
		m := newDeck(GinkgoT().Context(), repo.Host, repo, defaultConfig())
		m.active.prs = []pullRequest{cached}
		m.active.loadedAt = time.Now()
		return m, m.active
	}

	It("updates both views and ignores a repository refresh that predates the request", func() {
		m, current := deckWithPR()
		m.load()
		stale := deckLoaded{view: current, generation: current.generation, results: deckResults{prs: []pullRequest{cached}}}
		m.switchView(m.queue)
		m.Update(deckLoaded{view: m.queue, generation: m.queue.generation})
		m.Update(reviewRequested{pr: request.asPending(pullRequest{pullRequestRef: cached.pullRequestRef})})
		m.Update(stale)

		want := cached
		want.ReviewRequested = true
		Expect(current.prs).To(Equal([]pullRequest{want}))
		Expect(m.queue.prs).To(Equal(current.prs))
		Expect(m.queue.unindexed).To(Equal(current.prs))
	})

	It("replaces the old host's queue while keeping the checkout on its original host", func() {
		m, current := deckWithPR()
		m.queue.prs, m.queue.unindexed = []pullRequest{unindexed}, []pullRequest{unindexed}
		incoming := pullRequest{
			pullRequestRef: pullRequestRef{Host: "git.example.com", RepoName: "org/api", PrNumber: 1},
			ID:             "other", ReviewRequested: true,
		}
		m.Update(reviewRequested{pr: incoming})

		Expect(m.queueHost).To(Equal(incoming.Host))
		Expect(m.queue.prs).To(Equal([]pullRequest{incoming}))
		Expect(m.queue.unindexed).To(Equal([]pullRequest{incoming}))
		Expect(m.hostFor(current)).To(Equal("github.com"))
		Expect(current.prs).To(Equal([]pullRequest{cached}))
	})

	It("leaves the queue and cached PR unchanged when GitHub refuses a request", func() {
		m, current := deckWithPR()
		pending := pullRequest{ID: "pending", ReviewRequested: true}
		m.queue.prs, m.queue.unindexed = []pullRequest{pending, cached}, []pullRequest{pending}
		current.operation = requestingReview
		refused := errors.New("review refused")
		m.Update(reviewRequested{err: refused})

		Expect(current.operation).To(Equal(idle))
		Expect(current.err).To(MatchError(refused))
		Expect(current.prs).To(Equal([]pullRequest{cached}))
		Expect(m.queue.prs).To(Equal([]pullRequest{pending, cached}))
		Expect(m.queue.unindexed).To(Equal([]pullRequest{pending}))
	})
}

func describeRefreshPolicy(t *testing.T) {
	var m *deck
	var current *prView
	BeforeEach(func() {
		m = newDeck(GinkgoT().Context(), "github.com", &repository.Repository{Host: "github.com"}, config{RefreshInterval: 15 * time.Second})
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
		result := deckResults{prs: []pullRequest{{ID: "pr"}}}
		update := deckLoaded{view: current, generation: current.generation, results: result}
		m.Update(refreshTick{})
		m.switchView(m.queue)
		m.Update(update)
		Expect(current.deckResults).To(Equal(result))
		Expect(current.operation).To(Equal(idle))
		Expect(m.queue.operation).To(Equal(loadingDeck))
		Expect(m.queue.prs).To(BeEmpty())
	})

	It("keeps cached results and reports a failed refresh", func() {
		pr := pullRequest{ID: "pr", HasNewReplies: true}
		current.deckResults = deckResults{prs: []pullRequest{pr}, partial: true}
		m.load()
		offline := errors.New("offline")
		m.Update(deckLoaded{view: current, generation: current.generation, err: offline})
		Expect(current.operation).To(Equal(idle))
		Expect(current.err).To(MatchError(offline))
		Expect(current.prs).To(Equal([]pullRequest{pr}))
		Expect(current.partial).To(BeTrue())
	})

	DescribeTable("pauses both views on the same host", func(retryAfter string, resetAfter, wait time.Duration) {
		synctest.Test(t, func(*testing.T) {
			defer GinkgoRecover()
			headers := make(http.Header)
			headers.Set("Retry-After", retryAfter)
			headers.Set("X-RateLimit-Remaining", "0")
			headers.Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(resetAfter).Unix(), 10))
			m.limitFor("github.com").pause(headers)
			m.load()
			Expect(current.operation).To(Equal(idle))
			m.switchView(m.queue)
			synctest.Sleep(wait - time.Second)
			m.Update(refreshTick{})
			Expect(m.queue.operation).To(Equal(idle))
			synctest.Sleep(time.Second)
			m.Update(refreshTick{})
			Expect(m.queue.operation).To(Equal(loadingDeck))
		})
	},
		Entry("until the later quota reset", "30", 90*time.Second, 90*time.Second),
		Entry("until the longer retry delay expires", "120", 30*time.Second, 2*time.Minute),
	)

	It("backs off repeated limits without a retry time and resets after success", func() {
		synctest.Test(t, func(*testing.T) {
			defer GinkgoRecover()
			limit := m.limitFor("github.com")
			for _, delay := range []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute} {
				limit.pause(nil)
				until, paused := limit.pausedUntil()
				Expect(paused).To(BeTrue())
				Expect(time.Until(until)).To(Equal(delay))
				synctest.Sleep(delay)
			}
			limit.finish(nil)
			limit.pause(nil)
			until, _ := limit.pausedUntil()
			Expect(time.Until(until)).To(Equal(time.Minute))
		})
	})
}
