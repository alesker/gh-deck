package pullrequest

import (
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestPullRequest(t *testing.T) {
	RegisterFailHandler(Fail)
	Describe("Queue composition", describeQueue)
	Describe("Review actions", describeReviewActions)
	RunSpecs(t, "Pull request")
}

func describeQueue() {
	It("puts direct requests first and sorts each group by latest update", func() {
		first := PullRequest{ID: "first", ReviewRequested: true, UpdatedAt: time.Unix(2, 0)}
		second := PullRequest{ID: "second", ReviewRequested: true, UpdatedAt: time.Unix(1, 0)}
		third := PullRequest{ID: "third", UpdatedAt: time.Unix(4, 0)}
		last := PullRequest{ID: "last", UpdatedAt: time.Unix(3, 0)}
		prs := []PullRequest{last, second, third, first}
		sortQueue(prs)
		Expect(prs).To(Equal([]PullRequest{first, second, third, last}))
	})

	reviewed := time.Unix(1, 0)
	DescribeTable("counts each PR in one category", func(pr PullRequest, want QueueCounts) {
		results := Results{PRs: []PullRequest{pr}}
		Expect(results.Counts()).To(Equal(want))
	},
		Entry("your own PR takes priority over review history", PullRequest{ViewerDidAuthor: true, ReviewedAt: reviewed}, QueueCounts{Yours: 1}),
		Entry("a direct request is pending", PullRequest{ReviewRequested: true}, QueueCounts{Pending: 1}),
		Entry("a changed head is pending", PullRequest{ReviewedAt: reviewed, ChangedSinceReview: true}, QueueCounts{Pending: 1}),
		Entry("a reply alone stays reviewed", PullRequest{ReviewedAt: reviewed, HasNewReplies: true}, QueueCounts{Reviewed: 1}),
		Entry("other involvement", PullRequest{}, QueueCounts{Other: 1}),
	)
}

func describeReviewActions() {
	reviewedAt := time.Unix(10, 0)
	It("distinguishes the first review request from a repeat request", func() {
		pr := PullRequest{ReviewRequested: true}
		Expect(pr.Actions()).To(Equal(Review))
		pr.ReviewedAt = reviewedAt
		Expect(pr.Actions()).To(Equal(ReReview))
	})
}
