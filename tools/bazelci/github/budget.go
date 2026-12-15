package github

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"strconv"
	"sync"
)

// ErrBudget is the refusal of a request a Client did not make because the API budget it read last
// was under the floor it keeps. The client never waits for the budget's reset: a reader that holds
// a runner while it sleeps spends the runner on nothing, so it leaves the rest to its next run.
var ErrBudget = errors.New("the API budget is under the floor this reader keeps")

// SharedFloor is the floor a reader of a budget every workflow run of the repository draws on keeps
// for the others: the smaller of 5,000 calls and half the hourly limit.
func SharedFloor(limit int) int { return min(5000, limit/2) }

// budget is the newest X-RateLimit-Limit and X-RateLimit-Remaining any answer carried, a redirect
// of a download included, the floor under which the client makes no more requests, and the count
// of answers that carried them, in all and by endpoint.
type budget struct {
	mu               sync.Mutex
	known            bool
	limit, remaining int
	floor            func(limit int) int
	calls            int
	byEndpoint       map[string]int
}

// transport records the rate headers of every answer next carries.
func (b *budget) transport(next http.RoundTripper) http.RoundTripper {
	return roundTrip(func(req *http.Request) (*http.Response, error) {
		resp, err := next.RoundTrip(req)
		if err == nil {
			b.record(req.URL.Path, resp.Header)
		}
		return resp, err
	})
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func (b *budget) record(path string, h http.Header) {
	limit, errLimit := strconv.Atoi(h.Get("X-RateLimit-Limit"))
	remaining, errRemaining := strconv.Atoi(h.Get("X-RateLimit-Remaining"))
	if errLimit != nil || errRemaining != nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.known, b.limit, b.remaining = true, limit, remaining
	b.calls++
	if b.byEndpoint == nil {
		b.byEndpoint = map[string]int{}
	}
	b.byEndpoint[endpoint(path)]++
}

// endpoints names the REST paths a reader calls, by the shape of the path after the repository.
var endpoints = []struct {
	name    string
	pattern *regexp.Regexp
}{
	{"run list", regexp.MustCompile(`^/actions/workflows/[^/]+/runs$`)},
	{"run", regexp.MustCompile(`^/actions/runs/\d+$`)},
	{"job list", regexp.MustCompile(`^/actions/runs/\d+/attempts/\d+/jobs$`)},
	{"artifact list", regexp.MustCompile(`^/actions/runs/\d+/artifacts$`)},
	{"artifact download", regexp.MustCompile(`^/actions/artifacts/\d+/zip$`)},
	{"artifact", regexp.MustCompile(`^/actions/artifacts/\d+$`)},
	{"named artifact list", regexp.MustCompile(`^/actions/artifacts$`)},
	{"job log", regexp.MustCompile(`^/actions/jobs/\d+/logs$`)},
	{"commit list", regexp.MustCompile(`^/commits$`)},
	{"commit", regexp.MustCompile(`^/(git/)?commits/[^/]+$`)},
	{"compare", regexp.MustCompile(`^/compare/`)},
}

var repositoryPath = regexp.MustCompile(`^.*?/repos/[^/]+/[^/]+`)

// endpoint names the endpoint of a request's path, or "other".
func endpoint(path string) string {
	rest := repositoryPath.ReplaceAllString(path, "")
	for _, e := range endpoints {
		if e.pattern.MatchString(rest) {
			return e.name
		}
	}
	return "other"
}

// check refuses a request while the budget last read is under the floor.
func (b *budget) check() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.floor == nil || !b.known {
		return nil
	}
	if floor := b.floor(b.limit); b.remaining < floor {
		return fmt.Errorf("%w: %d of %d calls left, under %d", ErrBudget, b.remaining, b.limit, floor)
	}
	return nil
}

// KeepBudget makes the client refuse each request, with ErrBudget, once an answer has said that
// fewer calls are left than floor of the hourly limit.
func (c *Client) KeepBudget(floor func(limit int) int) {
	c.budget.mu.Lock()
	defer c.budget.mu.Unlock()
	c.budget.floor = floor
}

// Calls is the count of the client's answers that counted against the budget.
func (c *Client) Calls() int {
	c.budget.mu.Lock()
	defer c.budget.mu.Unlock()
	return c.budget.calls
}

// CallsByEndpoint is Calls split by the endpoint each answer came from.
func (c *Client) CallsByEndpoint() map[string]int {
	c.budget.mu.Lock()
	defer c.budget.mu.Unlock()
	return maps.Clone(c.budget.byEndpoint)
}
