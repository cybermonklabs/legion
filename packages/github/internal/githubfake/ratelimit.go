package githubfake

import (
	"net/http"
	"strconv"
	"time"
)

// The two core counters each installation has: a compare, a pull request read and a commit read
// move CounterA, every other installation-token read CounterB.
const (
	CounterA = 0
	CounterB = 1
)

// limit is each counter's requests an hour.
const limit = 15000

// window is one counter of one installation: what it counted since its last reset, and its next.
type window struct {
	used  int
	reset int64
}

// stamp writes the counter's X-RateLimit headers as GitHub writes them.
func (w *window) stamp(h http.Header) {
	h.Set("X-RateLimit-Limit", strconv.Itoa(limit))
	h.Set("X-RateLimit-Remaining", strconv.Itoa(max(limit-w.used, 0)))
	h.Set("X-RateLimit-Used", strconv.Itoa(w.used))
	h.Set("X-RateLimit-Reset", strconv.FormatInt(w.reset, 10))
	h.Set("X-RateLimit-Resource", "core")
}

// window is counter of installation at now: made at its first use, with counter A resetting half
// an hour before counter B, and emptied at each reset it has passed, read when asked rather than
// by a timer. The caller holds s.mu.
func (s *Server) window(installation int64, counter int, now time.Time) *window {
	pair, ok := s.windows[installation]
	if !ok {
		pair = &[2]window{{reset: now.Unix() + 1800}, {reset: now.Unix() + 3600}}
		s.windows[installation] = pair
	}
	w := &pair[counter]
	if passed := now.Unix() - w.reset; passed >= 0 {
		w.used = 0
		w.reset += 3600 * (passed/3600 + 1)
	}
	return w
}

// counterOf is the counter a path's request moves.
func counterOf(segs []string) int {
	var rest []string
	switch {
	case len(segs) >= 3 && segs[0] == "repos":
		rest = segs[3:]
	case len(segs) >= 2 && segs[0] == "repositories":
		rest = segs[2:]
	}
	if len(rest) > 0 {
		switch rest[0] {
		case "compare", "pulls", "commits":
			return CounterA
		}
	}
	return CounterB
}

// rateLimit is GET /rate_limit's answer, which names counter B's window as core. The caller holds
// s.mu.
func (s *Server) rateLimit(token *Token) reply {
	w := s.window(token.Installation, CounterB, s.now())
	core := map[string]any{"limit": limit, "used": w.used, "remaining": max(limit-w.used, 0), "reset": w.reset, "resource": "core"}
	return jsonReply(http.StatusOK, map[string]any{"resources": map[string]any{"core": core}, "rate": core})
}

// Hold makes every installation-token request answer GitHub's secondary-limit refusal, 403 with
// Retry-After, until retryAfter passes on the fake's clock; Hold(0) lifts it.
func (s *Server) Hold(retryAfter time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.holdUntil = s.now().Add(retryAfter)
}

// Exhaust spends counter (CounterA or CounterB) of every installation the fake holds, so its
// requests answer GitHub's primary-limit refusal until the counter's reset.
func (s *Server) Exhaust(counter int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for id := range s.installations {
		s.window(id, counter, now).used = limit
	}
}
