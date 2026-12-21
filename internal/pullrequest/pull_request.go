package pullrequest

import (
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	hostPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9.-]*$`)
	prPath      = regexp.MustCompile(`^/([a-zA-Z0-9_-]+)/([a-zA-Z0-9_.-]+)/pull/([0-9]+)(/|$)`)
)

// These fields are also available to shortcut templates.
type Ref struct {
	Host     string
	RepoName string
	PrNumber int
	URL      string
}

func ParseURL(raw string) (Ref, error) {
	invalid := fmt.Errorf("paste a full pull request URL: https://HOST/OWNER/REPO/pull/NUMBER")
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" || u.User != nil ||
		!hostPattern.MatchString(u.Hostname()) || (u.Port() != "" && u.Port() != "443") {
		return Ref{}, invalid
	}
	match := prPath.FindStringSubmatch(u.Path)
	if match == nil || match[2] == "." || match[2] == ".." {
		return Ref{}, invalid
	}
	number, err := strconv.Atoi(match[3])
	if err != nil || number <= 0 {
		return Ref{}, invalid
	}
	host := u.Hostname()
	repo := match[1] + "/" + match[2]
	return Ref{
		Host:     host,
		RepoName: repo,
		PrNumber: number,
		URL:      fmt.Sprintf("https://%s/%s/pull/%d", host, repo, number),
	}, nil
}

type Author struct {
	Login string
	Name  string
}

type PullRequest struct {
	Ref
	ID                   string
	Title                string
	CreatedAt, UpdatedAt time.Time
	ReviewRequested      bool
	ViewerDidAuthor      bool
	ReviewedAt           time.Time
	ChangedSinceReview   bool
	HasUnresolvedThreads bool
	HasNewReplies        bool
	Author               Author
	Draft                bool
	ReviewDecision       string
	CI                   string
	Conflicts            bool
	Threads, Comments    *int
	Additions, Deletions *int // A newly requested PR can lack diff stats until the next search.
}
