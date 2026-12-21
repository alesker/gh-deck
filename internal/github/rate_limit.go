package github

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	ghapi "github.com/cli/go-gh/v2/pkg/api"
)

// Both tabs can have a refresh in flight against the same GitHub host.
type RateLimit struct {
	mu    sync.Mutex
	until time.Time
	delay time.Duration
}

func (l *RateLimit) PausedUntil() (time.Time, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.until, time.Now().Before(l.until)
}

func (l *RateLimit) pause(headers http.Header) {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := time.Now()
	var until time.Time
	retry := headers.Get("Retry-After")
	if seconds, err := strconv.ParseInt(retry, 10, 32); err == nil && seconds > 0 {
		until = now.Add(time.Duration(seconds) * time.Second)
	} else if date, err := http.ParseTime(retry); err == nil {
		until = date.Local()
	}
	if headers.Get("X-RateLimit-Remaining") == "0" {
		if reset, err := strconv.ParseInt(headers.Get("X-RateLimit-Reset"), 10, 64); err == nil && time.Unix(reset, 0).After(until) {
			until = time.Unix(reset, 0)
		}
	}
	if !until.After(now) {
		l.delay = min(max(l.delay*2, time.Minute), time.Hour)
		until = now.Add(l.delay)
	}
	if until.After(l.until) {
		l.until = until
	}
}

func (l *RateLimit) Finish(err error) {
	if err == nil {
		l.mu.Lock()
		if !l.until.After(time.Now()) {
			l.delay = 0
		}
		l.mu.Unlock()
		return
	}
	if e, ok := errors.AsType[*ghapi.HTTPError](err); ok {
		if e.StatusCode == http.StatusTooManyRequests || (e.StatusCode == http.StatusForbidden &&
			(e.Headers.Get("Retry-After") != "" || e.Headers.Get("X-RateLimit-Remaining") == "0" || rateLimitMessage(e.Message))) {
			l.pause(e.Headers)
		}
	}
	if e, ok := errors.AsType[*ghapi.GraphQLError](err); ok {
		for _, item := range e.Errors {
			if item.Type == "RATE_LIMITED" || rateLimitMessage(item.Message) {
				l.pause(nil)
				return
			}
		}
	}
}

func rateLimitMessage(message string) bool {
	return strings.Contains(strings.ToLower(message), "rate limit")
}

// GitHub can report throttling with HTTP 200. go-gh exposes headers only
// for HTTP errors, so inspect successful responses before GraphQL decoding.
type rateLimitTransport struct {
	base  http.RoundTripper
	limit *RateLimit
	// Each refresh pages sequentially, with its own transport. Count a limit
	// from the last response's headers only once, even if its body reports it too.
	headerLimited atomic.Bool
}

func (t *rateLimitTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	// A previous page or another tab may have exhausted the quota.
	if until, paused := t.limit.PausedUntil(); paused {
		if req.Body != nil {
			req.Body.Close()
		}
		return nil, fmt.Errorf("rate limited until %s", until.Format(time.TimeOnly))
	}
	resp, err := t.base.RoundTrip(req)
	limited := err == nil && resp.StatusCode == http.StatusOK &&
		(resp.Header.Get("X-RateLimit-Remaining") == "0" || resp.Header.Get("Retry-After") != "")
	t.headerLimited.Store(limited)
	if limited {
		t.limit.pause(resp.Header)
	}
	return resp, err
}
