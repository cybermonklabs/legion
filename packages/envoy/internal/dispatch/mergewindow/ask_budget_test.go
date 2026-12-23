package mergewindow_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// The budget follows why a pass stopped, as the pass itself records it (ask), not only what the
// worker replied. With a budget of 128, a ready #53 of 96 questions and a ready #60 of 33, the
// pass sends every request at once to a worker that answers some of them at once and holds the
// others with no reply:
//   - a request the pass's context ends, while the worker never replies, as a worker that ignores
//     the deadline, one whose clock runs more than 5 s behind, or a reply delayed past the 5 s
//     margin does: the budget falls to the usable verdicts the pass received.
//   - the deep review's pass: every request sent, the pass's clock runs out, 64 clean replies: the
//     budget falls to 64.
//   - a token that could not be minted, so the pass sends nothing: the budget stays 128.
func TestTheBudgetFollowsWhyAPassStopped(t *testing.T) {
	t.Parallel()
	s := window(append(queuedPulls(numbers1To(32)...),
		pull(51, issueAt("ACME", 60), layerOf(5, "main"), changesRequested),
		pull(52, issueAt("ACME", 61), layerOf(5, "b51"), changesRequested),
		pull(53, issueAt("ACME", 1), layerOf(5, "b52")),
		pull(60, issueAt("ACME", 2)))...)
	// warm brings e's pace for s to 128: the worker answers the first 128 questions of a pass.
	warm := func(e *mergewindow.Evaluator) {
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
	for _, c := range []struct {
		name  string
		token string
		// answers is which of the pass's requests, by their place in its order, the worker
		// answers at once; it holds every other one with no reply.
		answers func(k, requests int) bool
		// want is the budget after the pass, where 0 means the usable verdicts it received.
		want int
	}{
		{"one request ends with the pass's context, no reply", "token", func(k, requests int) bool { return k != 1 }, 0},
		{"every request sent, the pass's clock runs out, 64 clean replies", "token", func(k, _ int) bool { return k == 0 }, 64},
		{"a token that could not be minted sends nothing", "", func(int, int) bool { return true }, 128},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			e := &mergewindow.Evaluator{}
			warm(e)
			at := s
			at.BaseSHA = "stop"
			whole := answer(at)
			order := mergewindow.AskSequence(e, at.Repo, at, mergewindow.Answers{})
			requests := (len(order) + 63) / 64
			placeOf := map[conflicts.Question]int{}
			for k, q := range order {
				placeOf[q] = k / 64
			}
			var asked, usable atomic.Int64
			worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req conflicts.Request
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Questions) == 0 {
					http.Error(w, "bad request", http.StatusBadRequest)
					return
				}
				asked.Add(1)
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
			e.Worker = conflicts.NewClient(worker.URL, worker.Client())
			by := time.Now().Add(conflicts.DeadlineMargin + 3*time.Second)
			ctx, cancel := context.WithDeadline(t.Context(), by)
			defer cancel()
			mergewindow.Ask(ctx, e, at, c.token, by)
			want := c.want
			if want == 0 {
				want = int(usable.Load())
			}
			budget, paced := mergewindow.Budget(e, s.Repo)
			if !paced || budget != want {
				t.Fatalf("after a pass that sent %d of %d requests and got %d usable verdicts, the budget is %d (paced %t), want %d",
					asked.Load(), requests, usable.Load(), budget, paced, want)
			}
			if sent := asked.Load(); c.token == "" && sent != 0 || c.token != "" && (sent == 0 || usable.Load() == 0) {
				t.Fatalf("the pass sent %d of its %d requests and got %d usable verdicts", sent, requests, usable.Load())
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
