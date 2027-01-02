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

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

func budgetWindow() mergewindow.Snapshot {
	return window(append(queuedPulls(numbers1To(32)...),
		pull(51, issueAt("ACME", 60), layerOf(5, "main"), failedChecks),
		pull(52, issueAt("ACME", 61), layerOf(5, "b51"), failedChecks),
		pull(53, issueAt("ACME", 1), layerOf(5, "b52")),
		pull(60, issueAt("ACME", 2)))...)
}

func warmBudget(t *testing.T, e *mergewindow.Evaluator, s mergewindow.Snapshot) {
	t.Helper()
	for p := range 2 {
		at := windowAt(fmt.Sprintf("warm %d", p), s.PullRequests...)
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

func manyWindow() mergewindow.Snapshot {
	return window(append(queuedPulls(numbers1To(200)...), pull(1001, issueAt("ACME", 1)), pull(1002, issueAt("ACME", 2)))...)
}

func TestTheBudgetFollowsWhyAPassStopped(t *testing.T) {
	t.Parallel()
	s := budgetWindow()
	many := manyWindow()
	t.Run("no GitHub observation leaves a budgeted subject not judged", func(t *testing.T) {
		s := windowAt("next", budgetWindow().PullRequests...)
		for i := range s.PullRequests {
			if s.PullRequests[i].Number == 60 {
				s.PullRequests[i].GitHubReadiness = nil
			}
		}
		requireKind(t, evaluate(s).Heads, 60, mergewindow.NotJudged, "Not judged: #60 waits for its GitHub facts at its current head and base")
	})
	for _, c := range []struct {
		name         string
		token        string
		snap         *mergewindow.Snapshot
		answers      func(k, requests int) bool
		timeout      time.Duration
		cancelParent bool
		arrive       int
		want         int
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
			at = windowAt("stop", at.PullRequests...)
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
			next := windowAt("next", s.PullRequests...)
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

func TestAParentDeadlineKeepsTheBudgetHoweverLateItsRequestsReturn(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name        string
		many        bool
		parentFirst bool
		late        bool
		fail503     bool
	}{
		{name: "the parent's deadline 5 ms before by, the held requests return at once", parentFirst: true},
		{name: "the parent's deadline 5 ms before by, the held requests return once the clock crosses by",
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
			at = windowAt("stop", at.PullRequests...)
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
