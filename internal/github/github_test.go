package github

import (
	"testing"
	"testing/synctest"
	"time"

	"gh-deck/internal/pullrequest"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestGitHub(t *testing.T) {
	RegisterFailHandler(Fail)
	Describe("Queue composition", describeQueue)
	Describe("Review actions", describeReviewActions)
	Describe("Review requests", describeReviewRequests)
	Describe("Refresh policy", func() { describeRefreshPolicy(t) })
	RunSpecs(t, "GitHub")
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
		first := pullrequest.PullRequest{ID: "first", ReviewRequested: true, UpdatedAt: time.Unix(2, 0)}
		second := pullrequest.PullRequest{ID: "second", ReviewRequested: true, UpdatedAt: time.Unix(1, 0)}
		third := pullrequest.PullRequest{ID: "third", UpdatedAt: time.Unix(4, 0)}
		last := pullrequest.PullRequest{ID: "last", UpdatedAt: time.Unix(3, 0)}
		prs := []pullrequest.PullRequest{last, second, third, first}
		SortPullRequests(prs)
		Expect(prs).To(Equal([]pullrequest.PullRequest{first, second, third, last}))
	})
}

func describeReviewActions() {
	reviewedAt := time.Unix(10, 0)
	DescribeTable("compares the head with the last submitted review", func(submitted time.Time, commit string, want pullrequest.ReviewActions) {
		node := prNode{URL: "https://github.com/org/api/pull/1", HeadRefOID: "head", UpdatedAt: reviewedAt.Add(time.Hour)}
		node.ViewerLatestReview.SubmittedAt = submitted
		node.ViewerLatestReview.Commit.OID = commit
		pr, err := node.pullRequest()
		Expect(err).NotTo(HaveOccurred())
		Expect(pr.Actions()).To(Equal(want))
	},
		Entry("a new commit requires re-review", reviewedAt, "old", pullrequest.ReReview),
		Entry("a title edit does not require re-review", reviewedAt, "head", pullrequest.ReviewActions(0)),
		Entry("a pending review does not count", time.Time{}, "old", pullrequest.ReviewActions(0)),
		Entry("an unknown reviewed commit is not evidence of a change", reviewedAt, "", pullrequest.ReviewActions(0)),
	)

	mine := reviewComment{State: "SUBMITTED", ViewerDidAuthor: true, PublishedAt: reviewedAt}
	reply := reviewComment{State: "SUBMITTED", PublishedAt: reviewedAt.Add(time.Hour)}
	answer := reviewComment{State: "SUBMITTED", ViewerDidAuthor: true, PublishedAt: reviewedAt.Add(2 * time.Hour)}
	draft := reviewComment{State: "PENDING", ViewerDidAuthor: true, PublishedAt: reviewedAt}
	thread := func(comments ...reviewComment) reviewThread {
		return reviewThread{Comments: commentPage{Nodes: comments}}
	}
	open := thread(mine, reply)
	resolved := open
	resolved.IsResolved = true

	It("tracks requested changes and open comments independently on your PR", func(ctx SpecContext) {
		pr := pullrequest.PullRequest{ViewerDidAuthor: true, ReviewDecision: "CHANGES_REQUESTED"}
		Expect(loadThreads(ctx, nil, &pr, threadPage{Nodes: []reviewThread{open}})).To(Succeed())
		Expect(pr.Actions()).To(Equal(pullrequest.MakeChanges | pullrequest.ResolveComments))
		pr.ReviewDecision = "REVIEW_REQUIRED"
		Expect(pr.Actions()).To(Equal(pullrequest.ResolveComments))
		Expect(loadThreads(ctx, nil, &pr, threadPage{Nodes: []reviewThread{resolved, thread(draft)}})).To(Succeed())
		Expect(pr.Actions()).To(Equal(pullrequest.AwaitReview))
		pr.ReviewDecision = "CHANGES_REQUESTED"
		Expect(pr.Actions()).To(Equal(pullrequest.MakeChanges))
	})

	reviewed := pullrequest.PullRequest{ReviewedAt: reviewedAt}
	DescribeTable("checks for replies in discussions you joined", func(ctx SpecContext, pr pullrequest.PullRequest, discussion reviewThread, want pullrequest.ReviewActions) {
		Expect(loadThreads(ctx, nil, &pr, threadPage{Nodes: []reviewThread{discussion}})).To(Succeed())
		Expect(pr.Actions()).To(Equal(want))
	},
		Entry("a draft answer leaves a reply outstanding", reviewed, thread(mine, reply, draft), pullrequest.CheckReplies),
		Entry("a changed head also needs re-review", pullrequest.PullRequest{ReviewedAt: reviewedAt, ChangedSinceReview: true}, open, pullrequest.ReReview|pullrequest.CheckReplies),
		Entry("your later answer clears the reminder even out of order", reviewed, thread(mine, answer, reply), pullrequest.ReviewActions(0)),
		Entry("another review clears the reminder", pullrequest.PullRequest{ReviewedAt: answer.PublishedAt}, open, pullrequest.ReviewActions(0)),
		Entry("resolving the thread clears the reminder", reviewed, resolved, pullrequest.ReviewActions(0)),
		Entry("draft participation does not count", reviewed, thread(draft, reply), pullrequest.ReviewActions(0)),
	)
}

func describeReviewRequests() {
	cached := pullrequest.PullRequest{
		Ref: pullrequest.Ref{Host: "github.com", RepoName: "org/api", PrNumber: 1},
		ID:  "pr", Title: "Original", CI: "SUCCESS", ReviewedAt: time.Unix(1, 0),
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
}

func describeRefreshPolicy(t *testing.T) {
	It("backs off repeated limits without a retry time and resets after success", func() {
		synctest.Test(t, func(*testing.T) {
			defer GinkgoRecover()
			limit := &RateLimit{}
			for _, delay := range []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute} {
				limit.pause(nil)
				until, paused := limit.PausedUntil()
				Expect(paused).To(BeTrue())
				Expect(time.Until(until)).To(Equal(delay))
				synctest.Sleep(delay)
			}
			limit.Finish(nil)
			limit.pause(nil)
			until, _ := limit.PausedUntil()
			Expect(time.Until(until)).To(Equal(time.Minute))
		})
	})
}
