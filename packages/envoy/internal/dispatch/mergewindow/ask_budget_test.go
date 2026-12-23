package mergewindow_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// budgetWindow is the budget tests' window: 32 queued holders, a ready #53 of 96 questions on a
// stack whose lower layers #51 and #52 are not ready, and a ready #60 of 33.
func budgetWindow() mergewindow.Snapshot {
	return window(append(queuedPulls(numbers1To(32)...),
		pull(51, issueAt("ACME", 60), layerOf(5, "main"), changesRequested),
		pull(52, issueAt("ACME", 61), layerOf(5, "b51"), changesRequested),
		pull(53, issueAt("ACME", 1), layerOf(5, "b52")),
		pull(60, issueAt("ACME", 2)))...)
}

// warmBudget brings e's pace for s to 128: the worker answers the first 128 questions of a pass.
func warmBudget(t *testing.T, e *mergewindow.Evaluator, s mergewindow.Snapshot) {
	t.Helper()
	for p := range 2 {
		at := s
		at.BaseSHA = fmt.Sprintf("warm %d", p)
		whole := answer(at)
		order := mergewindow.AskSequence(e, at.Repo, at, mergewindow.Answers{})
		held := mergewindow.Answers{}
		for k, q := range order {
			key := mergewindow.ConflictKey{Base: at.BaseSHA, Below: q.Below, Head: q.Head, Protected: q.Protected}
			held[key] = deadlineError(q)
			if k < 128 {
				held[key] = whole[key]
			}
		}
		mergewindow.Served(e, at.Repo, at, held, order, len(order))
	}
	if budget, paced := mergewindow.Budget(e, s.Repo); !paced || budget != 128 {
		t.Fatalf("the warm passes left a budget of %d (paced %t), want 128", budget, paced)
	}
}

// manyWindow is a window of 200 queued holders and two ready pull requests, 401 questions a pass,
// seven requests, so a fifth request waits for one of the four in flight to end.
func manyWindow() mergewindow.Snapshot {
	return window(append(queuedPulls(numbers1To(200)...), pull(1001, issueAt("ACME", 1)), pull(1002, issueAt("ACME", 2)))...)
}

// The budget follows why a pass stopped, as the pass itself records it (ask), not only what the
// worker replied: it changes only where the pass's own deadline stopped it. With a budget of 128, a
// ready #53 of 96 questions and a ready #60 of 33, the pass sends every request at once to a worker
// that answers some of them at once and holds the others with no reply; each case first checks
// that the requests it expects reached the worker:
//   - a request the pass's context ends, while the worker never replies, as a worker that ignores
//     the deadline, one whose clock runs more than 5 s behind, or a reply delayed past the 5 s
//     margin does: the budget falls to the usable verdicts the pass received.
//   - the deep review's pass: every request sent, the pass's clock runs out, 64 clean replies: the
//     budget falls to 64.
//   - a token that could not be minted, so the pass sends nothing: the budget stays 128.
//   - the parent context cancelled before the pass's deadline, every request sent: 128.
//   - a request's own HTTP timeout while the pass's context is live: 128.
//   - seven requests, four held, and the fifth send waiting for a slot when the pass's clock runs
//     out: the budget falls to 1, and the stop is recorded without a data race (run it with -race).
func TestTheBudgetFollowsWhyAPassStopped(t *testing.T) {
	t.Parallel()
	s := budgetWindow()
	many := manyWindow()
	for _, c := range []struct {
		name  string
		token string
		// snap is the pass's window: s where it is nil, which the case warms to a budget of 128.
		snap *mergewindow.Snapshot
		// answers is which of the pass's requests, by their place in its order, the worker
		// answers at once; it holds every other one with no reply.
		answers func(k, requests int) bool
		// timeout is the HTTP client's own timeout for each request, 0 for none.
		timeout time.Duration
		// cancelParent cancels the pass's parent context once every request has arrived.
		cancelParent bool
		// arrive is how many requests reach the worker, -1 for every one the pass plans.
		arrive int
		// want is the budget after the pass, where 0 means the usable verdicts it received.
		want int
	}{
		{name: "one request ends with the pass's context, no reply", token: "token", answers: func(k, _ int) bool { return k != 1 }, arrive: -1},
		{name: "every request sent, the pass's clock runs out, 64 clean replies", token: "token", answers: func(k, _ int) bool { return k == 0 }, arrive: -1, want: 64},
		{name: "a token that could not be minted sends nothing", answers: func(int, int) bool { return true }, want: 128},
		{name: "the parent is cancelled before the pass's deadline, every request sent", token: "token", answers: func(int, int) bool { return false },
			cancelParent: true, arrive: -1, want: 128},
		{name: "a request's own HTTP timeout while the pass's context is live", token: "token", answers: func(k, _ int) bool { return k != 1 },
			timeout: time.Second, arrive: -1, want: 128},
		{name: "seven requests, four held, the fifth send blocked when the pass's clock runs out", token: "token", snap: &many,
			answers: func(int, int) bool { return false }, arrive: 4, want: 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			e := &mergewindow.Evaluator{}
			at := s
			if c.snap != nil {
				at = *c.snap
			} else {
				warmBudget(t, e, s)
			}
			at.BaseSHA = "stop"
			whole := answer(at)
			order := mergewindow.AskSequence(e, at.Repo, at, mergewindow.Answers{})
			requests := (len(order) + 63) / 64
			placeOf := map[conflicts.Question]int{}
			for k, q := range order {
				placeOf[q] = k / 64
			}
			parent, cancelParent := context.WithCancel(t.Context())
			defer cancelParent()
			var asked, usable atomic.Int64
			worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req conflicts.Request
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Questions) == 0 {
					http.Error(w, "bad request", http.StatusBadRequest)
					return
				}
				if asked.Add(1) == int64(requests) && c.cancelParent {
					cancelParent()
				}
				if !c.answers(placeOf[req.Questions[0]], requests) {
					<-r.Context().Done()
					return
				}
				res := conflicts.Response{}
				for _, q := range req.Questions {
					res.Answers = append(res.Answers, whole[mergewindow.ConflictKey{Base: at.BaseSHA, Below: q.Below, Head: q.Head, Protected: q.Protected}])
				}
				usable.Add(int64(len(req.Questions)))
				_ = json.NewEncoder(w).Encode(res)
			}))
			t.Cleanup(worker.Close)
			client := worker.Client()
			client.Timeout = c.timeout
			e.Worker = conflicts.NewClient(worker.URL, client)
			by := time.Now().Add(conflicts.DeadlineMargin + 3*time.Second)
			mergewindow.Ask(parent, e, at, c.token, by)
			arrive := c.arrive
			if arrive < 0 {
				arrive = requests
			}
			if got := asked.Load(); got != int64(arrive) {
				t.Fatalf("%d of the pass's %d requests reached the worker, want %d", got, requests, arrive)
			}
			want := c.want
			if want == 0 {
				want = int(usable.Load())
			}
			budget, paced := mergewindow.Budget(e, at.Repo)
			if !paced || budget != want {
				t.Fatalf("after a pass that sent %d of %d requests and got %d usable verdicts, the budget is %d (paced %t), want %d",
					asked.Load(), requests, usable.Load(), budget, paced, want)
			}
			if c.snap != nil {
				return
			}
			// The next pass, at a fresh base, sends #60's 33 first where the budget fell below
			// #53's 96, so a worker that answers them judges #60 at that pass; else #53's 96.
			next := s
			next.BaseSHA = "next"
			first := mergewindow.QuestionsOf(s, 60)
			if budget >= 96 {
				first = mergewindow.QuestionsOf(s, 53)
			}
			if order := mergewindow.AskSequence(e, next.Repo, next, mergewindow.Answers{}); !slices.Equal(order[:len(first)], first) {
				t.Fatalf("at a budget of %d the next pass sends %v first, want the %d questions of %s", budget, order[:3], len(first), first[0].Head)
			}
		})
	}
}

// unwinding is a conflict worker that is the pass's HTTP transport: it answers each request whose
// first question answer names at once, from whole, and holds every other one, sending its context
// on held, until release closes. A held request then returns its context's error, once that
// context has ended, or, with fail503, the worker's 503.
type unwinding struct {
	whole   mergewindow.Answers
	base    string
	answer  func(conflicts.Question) bool
	held    chan context.Context
	release chan struct{}
	fail503 bool
}

func (u *unwinding) RoundTrip(r *http.Request) (*http.Response, error) {
	var req conflicts.Request
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Questions) == 0 {
		return nil, fmt.Errorf("a request the worker cannot read: %v", err)
	}
	reply := func(status int, body []byte) *http.Response {
		return &http.Response{StatusCode: status, Status: fmt.Sprintf("%d %s", status, http.StatusText(status)),
			Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(body)), Request: r}
	}
	if u.answer(req.Questions[0]) {
		res := conflicts.Response{}
		for _, q := range req.Questions {
			res.Answers = append(res.Answers, u.whole[mergewindow.ConflictKey{Base: u.base, Below: q.Below, Head: q.Head, Protected: q.Protected}])
		}
		body, err := json.Marshal(res)
		if err != nil {
			return nil, err
		}
		return reply(http.StatusOK, body), nil
	}
	u.held <- r.Context()
	<-u.release
	if u.fail503 {
		return reply(http.StatusServiceUnavailable, []byte("busy")), nil
	}
	<-r.Context().Done()
	return nil, r.Context().Err()
}

// A parent's deadline is not the pass's, however late the requests it ended return: the budget
// follows why each request ended, as the pass saw it when it ended, never the clock at a later
// look. On a fake clock, with a budget of 128 and a worker that answers the pass's first request,
// 64 questions, at once and holds the others:
//   - the deep review's pass of #12464 (its run daemon-go-20261223T091508Z-5b0fa72e2a2f-
//     a44ce1245c412f1e at 5b0fa72e): a parent context whose deadline is 5 ms before the pass's,
//     by, ends the held requests, which return at once, or only once the clock has crossed by.
//     Both keep 128.
//   - the same parent deadline on the window of 401 questions, whose four held requests return
//     once the clock has crossed by while the fifth send waits for a slot: 128.
//   - a request that fails fast, with the worker's 503, but which the pass sees only once its own
//     deadline has passed: no cut either, 128.
func TestAParentDeadlineKeepsTheBudgetHoweverLateItsRequestsReturn(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		// many is the window of 401 questions, whose worker holds every request it gets.
		many bool
		// parentFirst gives the pass a parent whose deadline is 5 ms before by.
		parentFirst bool
		// late holds the ended requests until the clock has crossed by.
		late    bool
		fail503 bool
	}{
		{name: "the deep review's pass: the parent's deadline 5 ms before by, the held requests return at once", parentFirst: true},
		{name: "the deep review's pass: the parent's deadline 5 ms before by, the held requests return once the clock crosses by",
			parentFirst: true, late: true},
		{name: "the parent's deadline 5 ms before by, four held, the fifth send blocked, the held return once the clock crosses by",
			many: true, parentFirst: true, late: true},
		{name: "a fast 503 the pass sees only once its own deadline has passed", late: true, fail503: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			start := time.Date(2026, 12, 23, 9, 15, 8, 0, time.UTC)
			fake := clocktest.New(start)
			e := &mergewindow.Evaluator{Clock: fake}
			s := budgetWindow()
			warmBudget(t, e, s)
			at := s
			if c.many {
				at = manyWindow()
			}
			at.BaseSHA = "stop"
			order := mergewindow.AskSequence(e, at.Repo, at, mergewindow.Answers{})
			requests := (len(order) + 63) / 64
			first := map[conflicts.Question]bool{}
			holds := 4
			if !c.many {
				for _, q := range order[:64] {
					first[q] = true
				}
				holds = requests - 1
			}
			if holds < 1 || holds > 4 {
				t.Fatalf("the pass plans %d requests, %d of them held, want 1 to 4 held, all in flight at once", requests, holds)
			}
			u := &unwinding{whole: answer(at), base: at.BaseSHA, answer: func(q conflicts.Question) bool { return first[q] },
				held: make(chan context.Context, holds), release: make(chan struct{}), fail503: c.fail503}
			e.Worker = conflicts.NewClient("http://worker.test", &http.Client{Transport: u})
			by := start.Add(conflicts.DeadlineMargin + 3*time.Second)
			parent := t.Context()
			if c.parentFirst {
				ctx, cancel := fake.WithDeadline(parent, by.Add(-5*time.Millisecond))
				defer cancel()
				parent = ctx
			}
			// The driver ends the held requests' context, by the parent's deadline or the pass's
			// own, waits until each held request's context has ended, so the cause is set before
			// the clock moves on, then moves the clock past by where the case returns late.
			driven := make(chan struct{})
			go func() {
				defer close(driven)
				var held []context.Context
				for range holds {
					held = append(held, <-u.held)
				}
				if c.parentFirst {
					fake.Set(by.Add(-5 * time.Millisecond))
				} else {
					fake.Set(by.Add(time.Millisecond))
				}
				for _, ctx := range held {
					<-ctx.Done()
				}
				if c.late {
					fake.Set(by.Add(time.Millisecond))
				}
				close(u.release)
			}()
			answers := mergewindow.Ask(parent, e, at, "token", by)
			<-driven
			usable := 0
			for _, a := range answers {
				if a.Verdict != conflicts.VerdictError {
					usable++
				}
			}
			if want := len(first); usable != want {
				t.Fatalf("the pass got %d usable verdicts, want the %d the worker answered at once", usable, want)
			}
			if budget, paced := mergewindow.Budget(e, at.Repo); !paced || budget != 128 {
				t.Fatalf("after a pass whose held requests ended at the parent's deadline or failed fast, the budget is %d (paced %t), want 128",
					budget, paced)
			}
		})
	}
}
