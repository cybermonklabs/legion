package mergewindow_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A pass sends each request to the conflict worker with its own deadline, the moment it stops
// waiting on the evaluator's clock, and keeps no error answer: the pull request whose question the
// worker answered with the deadline's error is Not judged, and the next pass asks that question
// again, and it alone.
func TestAPassSendsItsDeadlineAndAsksAgainWhatTheWorkerDidNotAnswer(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	heads := map[int]string{}
	var prs []mergewindow.PullRequest
	for n := 1; n <= 4; n++ {
		heads[n] = fmt.Sprintf("%040x", n)
		prs = append(prs, pull(n, issueAt("ACME", n), atHead(heads[n])))
	}
	s := window(prs...)
	s.Repo, s.BaseSHA = mergewindowtest.Repo, strings.Repeat("b", 40)
	h.Evaluator.Load = func(context.Context, string, time.Time) (mergewindow.Snapshot, error) { return s, nil }
	needed := mergewindow.Needed(s)
	late := needed[len(needed)-1]

	var mu sync.Mutex
	var asked []conflicts.Request
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req conflicts.Request
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		asked = append(asked, req)
		first := len(asked) == 1
		mu.Unlock()
		res := conflicts.Response{}
		for _, q := range req.Questions {
			a := conflicts.Answer{Question: q, Verdict: conflicts.VerdictClean, Files: []string{}, Method: conflicts.MethodVersion}
			if first && q == late {
				a = deadlineError(q)
			}
			res.Answers = append(res.Answers, a)
		}
		_ = json.NewEncoder(w).Encode(res)
	}))
	t.Cleanup(worker.Close)
	h.Evaluator.Worker = conflicts.NewClient(worker.URL, worker.Client())

	before := h.Clock.Now()
	h.Pass()
	after := h.Clock.Now()
	mu.Lock()
	first := slices.Clone(asked)
	mu.Unlock()
	if len(first) != 1 || len(first[0].Questions) != len(needed) {
		t.Fatalf("the first pass sent %d requests, want one of its %d questions", len(first), len(needed))
	}
	if d := first[0].Deadline; d.Before(before.Add(5*time.Minute)) || d.After(after.Add(5*time.Minute)) {
		t.Fatalf("the request's deadline is %s, want the pass's, 5 minutes after it started between %s and %s", d, before, after)
	}
	if run, ok := h.GitHub.LatestCheckRun(late.Head); !ok || !strings.HasPrefix(run.Title, "Not judged:") {
		t.Fatalf("the pull request at %s, whose question has the deadline's error: %+v, want Not judged", late.Head, run)
	}

	h.Clock.Advance(time.Minute)
	h.Pass()
	mu.Lock()
	second := slices.Clone(asked[1:])
	mu.Unlock()
	if len(second) != 1 || !slices.Equal(second[0].Questions, []conflicts.Question{late}) {
		t.Fatalf("the next pass asked %+v, want the question the worker did not answer alone, %+v", second, late)
	}
	if run, ok := h.GitHub.LatestCheckRun(late.Head); !ok || strings.HasPrefix(run.Title, "Not judged:") {
		t.Fatalf("the pull request at %s once its question is answered: %+v, want judged", late.Head, run)
	}
}

// TestTheWindowKeepsAdmittingWhileTheBaseMovesAndFetchesStall is the merge window's pass of
// cybermonklabs/legion at 2026-12-22T23:13:42Z, which ended at its 5-minute deadline with
// answered=0 and admissions=[]: 1,026 open pull requests (read at 23:45Z), two of them members of a
// group the merge bot merges, 16,281 conflict questions at each base, and the base moving 11 times,
// 9 to 25 s apart, as it moved from 23:12:36Z to 23:14:37Z, each move a new base for every
// question. The real conflict worker reads the origin over http, and the origin holds, answering
// nothing, every lazy fetch of the file contents of four heads, one among the questions of each of
// the four requests a pass asks first in number order, as each of that pass's four requests waited
// inside such a fetch. At every base the pass must end by itself within a bound of the wall clock,
// with answers, and admit the top-ranked ready pull request.
func TestTheWindowKeepsAdmittingWhileTheBaseMovesAndFetchesStall(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	const (
		inFlight = 2
		holders  = 14
		open     = 1026
		// passBound is how long the test waits on the wall clock for a pass to end by itself before
		// it moves the evaluator's clock past the pass's deadline.
		passBound = time.Minute
	)
	stalled := []int{4, 8, 12, 16}
	gaps := []time.Duration{9, 10, 12, 9, 14, 25, 10, 11, 12, 9}
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	o := h.Origin
	work := h.Work()
	churn := func(edits map[int]string) string {
		var b strings.Builder
		for i := 1; i <= 200; i++ {
			line, ok := edits[i]
			if !ok {
				line = fmt.Sprintf("churn %d", i)
			}
			b.WriteString(line + "\n")
		}
		return b.String()
	}
	commits := []mergewindowtest.ImportedCommit{{Parent: o.SHA("main"), Message: "churn", Files: map[string]string{"churn.txt": churn(nil)}}}
	// Base k edits line k of churn.txt; a stalled head edits a line of its own far below, so its
	// landing merges the contents of churn.txt, and every other head adds a file of its own.
	for k := 1; k <= len(gaps)+1; k++ {
		commits = append(commits, mergewindowtest.ImportedCommit{Parent: fmt.Sprintf("#%d", k-1), Message: fmt.Sprintf("base %d", k),
			Files: map[string]string{"churn.txt": churn(map[int]string{k: fmt.Sprintf("base %d", k)})}})
	}
	for n := 1; n <= open; n++ {
		files := map[string]string{fmt.Sprintf("f/%d.txt", n): fmt.Sprintln(n)}
		if slices.Contains(stalled, n) {
			files["churn.txt"] = churn(map[int]string{100 + n: fmt.Sprintf("head %d", n)})
		}
		commits = append(commits, mergewindowtest.ImportedCommit{Parent: "#0", Message: fmt.Sprintf("head %d", n), Files: files})
	}
	shas := o.Import(t, work, commits...)
	o.Push(t, work, shas...)
	bases, heads := shas[1:len(gaps)+2], shas[len(gaps)+2:]
	origin := o.ServeStalling(t)
	for _, n := range stalled {
		origin.Stall(o.Git(t, work, "rev-parse", heads[n-1]+":churn.txt"))
	}

	worker := conflicts.NewHandler(t.TempDir(), origin.URL, 16)
	if err := conflicts.SetStallBound(worker, time.Second); err != nil {
		t.Fatal(err)
	}
	var answered atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := httptest.NewRecorder()
		worker.ServeHTTP(rec, r)
		var res conflicts.Response
		if r.URL.Path == "/v1/conflicts" && json.Unmarshal(rec.Body.Bytes(), &res) == nil {
			for _, a := range res.Answers {
				if a.Verdict != conflicts.VerdictError {
					answered.Add(1)
				}
			}
		}
		maps.Copy(w.Header(), rec.Header())
		w.WriteHeader(rec.Code)
		_, _ = w.Write(rec.Body.Bytes())
	}))
	t.Cleanup(server.Close)
	h.Evaluator.Worker = conflicts.NewClient(server.URL, server.Client())

	// The two members in flight rank highest, the holders next, from #open-inFlight down, and then
	// the pull requests that are not ready, by number, the stalled ones last of all.
	bot := &mergewindow.BotFacts{Takes: map[int]mergewindow.BotTake{}}
	var prs []mergewindow.PullRequest
	top := open - inFlight
	for n := 1; n <= open; n++ {
		head := atHead(heads[n-1])
		switch {
		case n > top:
			prs = append(prs, pull(n, issueAt("ACME", open-n+1), head))
			bot.InFlight = append(bot.InFlight, mergewindow.HeadRef{Number: n, Head: heads[n-1]})
		case n > top-holders:
			prs = append(prs, pull(n, issueAt("ACME", open-n+1), head))
			bot.Takes[n] = mergewindow.BotTake{Take: true}
		case slices.Contains(stalled, n):
			prs = append(prs, pull(n, issueAt("ACME", 5000+n), head, changesRequested))
		default:
			prs = append(prs, pull(n, issueAt("ACME", 100+n), head, changesRequested))
		}
	}
	var mu sync.Mutex
	base := bases[0]
	snapshot := func() mergewindow.Snapshot {
		mu.Lock()
		defer mu.Unlock()
		s := window(prs...)
		s.Repo, s.BaseSHA, s.Bot = mergewindowtest.Repo, base, bot
		return s
	}
	if n := len(mergewindow.Needed(snapshot())); n != 16281 {
		t.Fatalf("a pass asks %d questions, want 16,281", n)
	}
	h.Evaluator.Load = func(context.Context, string, time.Time) (mergewindow.Snapshot, error) { return snapshot(), nil }
	var admissions []mergewindow.Admission
	h.Evaluator.OnEvaluation = func(_ context.Context, _ string, _ mergewindow.Snapshot, e mergewindow.Evaluation) {
		mu.Lock()
		admissions = e.Admissions
		mu.Unlock()
	}

	for k, at := range bases {
		if k > 0 {
			h.Clock.Advance(gaps[k-1] * time.Second)
		}
		mu.Lock()
		base, admissions = at, nil
		mu.Unlock()
		before := answered.Load()
		started := time.Now()
		done := make(chan struct{})
		go func() {
			defer close(done)
			h.Pass()
		}()
		select {
		case <-done:
		case <-time.After(passBound):
			h.Clock.Advance(5 * time.Minute)
			<-done
			t.Fatalf("the pass at base %d of %d did not end by itself within %v: it ended at its deadline with %d answers and admissions %v; held fetches %d",
				k+1, len(bases), passBound, answered.Load()-before, numbers(admissions), origin.Held())
		}
		took := time.Since(started)
		mu.Lock()
		admitted := numbers(admissions)
		mu.Unlock()
		if got := answered.Load() - before; got == 0 || !slices.Contains(admitted, top) {
			t.Fatalf("the pass at base %d of %d took %v, answered %d questions and admitted %v, want answers and the top-ranked ready #%d among those admitted",
				k+1, len(bases), took, got, admitted, top)
		}
		t.Logf("base %d of %d: the pass took %v, answered %d questions and admitted %d pull requests", k+1, len(bases), took, answered.Load()-before, len(admitted))
	}
	if origin.Held() == 0 {
		t.Fatal("the origin held no fetch: no pass asked a question of a stalled head")
	}
}

// numbers is the numbers of admissions, in order.
func numbers(admissions []mergewindow.Admission) []int {
	var out []int
	for _, a := range admissions {
		out = append(out, a.Number)
	}
	return out
}
