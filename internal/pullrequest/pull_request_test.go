package pullrequest

import (
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestPullRequest(t *testing.T) {
	RegisterFailHandler(Fail)
	Describe("Review actions", describeReviewActions)
	RunSpecs(t, "Pull request")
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
