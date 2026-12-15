package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"time"
)

// ErrBudget is the refusal of a request a Client did not make because the API budget it read last
// was under the floor it keeps.
var ErrBudget = errors.New("the API budget is under the floor this reader keeps")

// SharedFloor is the floor a reader of a budget every workflow run of the repository draws on keeps
// for the others: the smaller of 5,000 calls and half the hourly limit.
func SharedFloor(limit int) int { return min(5000, limit/2) }

// budget is the newest X-RateLimit-Limit, X-RateLimit-Remaining and X-RateLimit-Reset any answer
// carried, a redirect of a download included, the floor under which the client makes no more
// requests, and until when a request under the floor waits for the budget's reset.
type budget struct {
	mu               sync.Mutex
	known            bool
	limit, remaining int
	reset            time.Time
	floor            func(limit int) int
	waitUntil        time.Time
	// calls counts the answers that carried the rate headers, and waited the time spent waiting
	// for a reset.
	calls  int
	waited time.Duration
}

// transport records the rate headers of every answer next carries.
func (b *budget) transport(next http.RoundTripper) http.RoundTripper {
	return roundTrip(func(req *http.Request) (*http.Response, error) {
		resp, err := next.RoundTrip(req)
		if err == nil {
			b.record(resp.Header)
		}
		return resp, err
	})
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func (b *budget) record(h http.Header) {
	limit, errLimit := strconv.Atoi(h.Get("X-RateLimit-Limit"))
	remaining, errRemaining := strconv.Atoi(h.Get("X-RateLimit-Remaining"))
	if errLimit != nil || errRemaining != nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.known, b.limit, b.remaining = true, limit, remaining
	b.calls++
	if reset, err := strconv.ParseInt(h.Get("X-RateLimit-Reset"), 10, 64); err == nil {
		b.reset = time.Unix(reset, 0)
	}
}

// check refuses a request while the budget last read is under the floor. Where the budget resets
// before the client's wait ends, it first waits for the reset, and then lets the request read the
// new budget.
func (b *budget) check(ctx context.Context) error {
	for {
		b.mu.Lock()
		if b.floor == nil || !b.known {
			b.mu.Unlock()
			return nil
		}
		floor := b.floor(b.limit)
		if b.remaining >= floor {
			b.mu.Unlock()
			return nil
		}
		err := fmt.Errorf("%w: %d of %d calls left, under %d", ErrBudget, b.remaining, b.limit, floor)
		reset, until := b.reset, b.waitUntil
		b.mu.Unlock()
		if until.IsZero() || reset.IsZero() || reset.After(until) {
			return err
		}
		timer := time.NewTimer(time.Until(reset) + time.Second)
		start := time.Now()
		select {
		case <-ctx.Done():
			timer.Stop()
			return err
		case <-timer.C:
		}
		b.mu.Lock()
		b.waited += time.Since(start)
		if !b.reset.After(reset) {
			b.known = false
		}
		b.mu.Unlock()
	}
}

// KeepBudget makes the client refuse each request, with ErrBudget, once an answer has said that
// fewer calls are left than floor of the hourly limit.
func (c *Client) KeepBudget(floor func(limit int) int) {
	c.budget.mu.Lock()
	defer c.budget.mu.Unlock()
	c.budget.floor = floor
}

// Spent is the API calls the client's answers counted against the budget, and the time its
// requests waited for the budget's reset, summed over concurrent requests.
func (c *Client) Spent() (calls int, waited time.Duration) {
	c.budget.mu.Lock()
	defer c.budget.mu.Unlock()
	return c.budget.calls, c.budget.waited
}

// WaitForBudget makes a request under the floor wait for the budget's reset, where the reset comes
// before until, rather than fail.
func (c *Client) WaitForBudget(until time.Time) {
	c.budget.mu.Lock()
	defer c.budget.mu.Unlock()
	c.budget.waitUntil = until
}
