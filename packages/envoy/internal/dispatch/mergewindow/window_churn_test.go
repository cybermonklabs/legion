package mergewindow_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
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

// A pass sends no request the worker cannot work on: the worker answers a request that reaches it
// less than conflicts.DeadlineMargin before its deadline at once, with the deadline's error for
// every question, so such a request would only mark its questions sent and move the next pass's
// cursor past them unasked. The worker here answers the first request once the evaluator's clock
// is 3 s before the pass's deadline: the pass, with 14 requests' worth of questions, sends no
// request after the four already in flight.
func TestAPassSendsNoRequestTheWorkerCannotWorkOn(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	var prs []mergewindow.PullRequest
	for n := 1; n <= 30; n++ {
		prs = append(prs, pull(n, issueAt("ACME", n), atHead(fmt.Sprintf("%040x", n))))
	}
	s := window(prs...)
	s.Repo, s.BaseSHA = mergewindowtest.Repo, strings.Repeat("b", 40)
	h.Evaluator.Load = func(context.Context, string, time.Time) (mergewindow.Snapshot, error) { return s, nil }
	if n := len(mergewindow.Needed(s)); n <= 5*64 {
		t.Fatalf("a pass asks %d questions, want more than five requests' worth", n)
	}
	var mu sync.Mutex
	requests, undated := 0, 0
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req conflicts.Request
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		requests++
		switch {
		case req.Deadline.IsZero():
			undated++
		case requests == 1:
			h.Clock.Advance(req.Deadline.Sub(h.Clock.Now()) - 3*time.Second)
		}
		mu.Unlock()
		res := conflicts.Response{}
		for _, q := range req.Questions {
			res.Answers = append(res.Answers, conflicts.Answer{Question: q, Verdict: conflicts.VerdictClean, Files: []string{}, Method: conflicts.MethodVersion})
		}
		_ = json.NewEncoder(w).Encode(res)
	}))
	t.Cleanup(worker.Close)
	h.Evaluator.Worker = conflicts.NewClient(worker.URL, worker.Client())
	h.Pass()
	mu.Lock()
	defer mu.Unlock()
	if undated > 0 {
		t.Fatalf("the pass sent %d of its %d requests with no deadline", undated, requests)
	}
	if requests == 0 || requests > 4 {
		t.Fatalf("the pass sent %d requests, want at most the four in flight when its clock passed the deadline less the margin", requests)
	}
}

// TestTheWindowKeepsAdmittingWhileTheBaseMovesAndFetchesStall is the merge window's pass of
// cybermonklabs/legion at 2026-12-22T23:13:42Z, which ended at its 5-minute deadline with
// answered=0 and admissions=[]: 1,026 open pull requests (read at 23:45Z), two of them members of a
// group the merge bot merges, about which every subject asks, and 16,281 conflict questions at
// each base. While passes run, the base moves 11 times, 9 to 25 s apart on the wall clock, as it
// moved from 23:12:36Z to 23:14:37Z, and a request at each new base reaches the real conflict
// worker, which reads the origin over http, as the forward-merge request did at 23:13:46Z. The
// first lazy fetch of each base's contents, the one the step-2 merge of that base with a member in
// flight starts, which every subject's question about that member shares, the origin holds and
// answers nothing to. Each pass must end by itself within a bound of the wall clock, with answers,
// and admit the top-ranked ready pull request, and every subject must be judged in one of any two
// passes in a row. With no stall bound and no deadline, the first pass waits on the held fetch to
// its deadline and admits none.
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
	top := open - inFlight
	commits := []mergewindowtest.ImportedCommit{{Parent: o.SHA("main"), Message: "churn", Files: map[string]string{"churn.txt": churn(nil)}}}
	// Base k edits line k of churn.txt and each member in flight a line of its own far below, so a
	// step-2 merge of a base with a member merges the contents of churn.txt; every head adds a file
	// of its own.
	for k := 1; k <= len(gaps)+1; k++ {
		commits = append(commits, mergewindowtest.ImportedCommit{Parent: fmt.Sprintf("#%d", k-1), Message: fmt.Sprintf("base %d", k),
			Files: map[string]string{"churn.txt": churn(map[int]string{k: fmt.Sprintf("base %d", k)})}})
	}
	for n := 1; n <= open; n++ {
		files := map[string]string{fmt.Sprintf("f/%d.txt", n): fmt.Sprintln(n)}
		if n > top {
			files["churn.txt"] = churn(map[int]string{150 + 10*(n-top): fmt.Sprintf("in flight %d", n)})
		}
		commits = append(commits, mergewindowtest.ImportedCommit{Parent: "#0", Message: fmt.Sprintf("head %d", n), Files: files})
	}
	shas := o.Import(t, work, commits...)
	o.Push(t, work, shas...)
	bases, heads := shas[1:len(gaps)+2], shas[len(gaps)+2:]
	origin := o.ServeStalling(t)
	for _, base := range bases {
		origin.StallOnce(o.Git(t, work, "rev-parse", base+":churn.txt"))
	}

	worker := conflicts.NewHandler(t.TempDir(), origin.URL, 16)
	if err := conflicts.SetStallBound(worker, time.Second); err != nil {
		t.Fatal(err)
	}
	// answered counts the answers of the evaluator's requests alone: the base mover sends its
	// requests to a server of its own (mover), which counts nothing.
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

	// The two members in flight rank highest, the holders next, from #top down, and then the pull
	// requests that are not ready, by number.
	bot := &mergewindow.BotFacts{Takes: map[int]mergewindow.BotTake{}}
	var prs []mergewindow.PullRequest
	for n := 1; n <= open; n++ {
		head := atHead(heads[n-1])
		switch {
		case n > top:
			prs = append(prs, pull(n, issueAt("ACME", open-n+1), head))
			bot.InFlight = append(bot.InFlight, mergewindow.HeadRef{Number: n, Head: heads[n-1]})
		case n > top-holders:
			prs = append(prs, pull(n, issueAt("ACME", open-n+1), head))
			bot.Takes[n] = mergewindow.BotTake{Take: true}
		default:
			prs = append(prs, pull(n, issueAt("ACME", 100+n), head, changesRequested))
		}
	}
	var mu sync.Mutex
	base := bases[0]
	var passBase string
	var receivedNewBaseDuringPass bool
	snapshot := func(at string) mergewindow.Snapshot {
		s := window(prs...)
		s.Repo, s.BaseSHA, s.Bot = mergewindowtest.Repo, at, bot
		return s
	}
	if n := len(mergewindow.Needed(snapshot(base))); n != 16281 {
		t.Fatalf("a pass asks %d questions, want 16,281", n)
	}
	h.Evaluator.Load = func(context.Context, string, time.Time) (mergewindow.Snapshot, error) {
		mu.Lock()
		defer mu.Unlock()
		passBase = base
		return snapshot(passBase), nil
	}
	var admissions []mergewindow.Admission
	judged := map[int]bool{}
	h.Evaluator.OnEvaluation = func(_ context.Context, _ string, _ mergewindow.Snapshot, e mergewindow.Evaluation) {
		mu.Lock()
		defer mu.Unlock()
		admissions = e.Admissions
		for _, v := range e.Heads {
			for _, p := range v.PullRequests {
				if p.Kind != mergewindow.NotJudged {
					judged[p.Number] = true
				}
			}
		}
	}
	moverServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var req conflicts.Request
		if err := json.Unmarshal(body, &req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		// A mover request can arrive late. Count only a base newer than the one the pass loaded.
		if passBase != "" && slices.Index(bases, req.Base) > slices.Index(bases, passBase) {
			receivedNewBaseDuringPass = true
		}
		mu.Unlock()
		r.Body = io.NopCloser(bytes.NewReader(body))
		worker.ServeHTTP(w, r)
	}))
	t.Cleanup(moverServer.Close)
	mover := conflicts.NewClient(moverServer.URL, moverServer.Client())
	// move sends a question of the base it moves to, about a holder, to the worker, as another of
	// its callers does, on a goroutine of its own, and does not wait for the answer. It moves the
	// worker's base and reads no file contents, so it starts no fetch the origin holds, and each
	// held fetch is one an evaluator pass's question started.
	move := func(at string) {
		go func() {
			_, _ = mover.Conflicts(t.Context(), conflicts.Request{Repo: mergewindowtest.Repo, Base: at,
				Questions: []conflicts.Question{{Head: heads[0], Protected: heads[top-1]}}})
		}()
	}
	// signals carries a token for each move, and moved closes once the last move's token is sent: a
	// pass runs once the base has moved since the last one, as a new base makes a pass due, while
	// the moves after it go on during the pass.
	signals := make(chan struct{}, len(gaps)+1)
	move(bases[0])
	signals <- struct{}{}
	moved := make(chan struct{})
	go func() {
		defer close(moved)
		for k, gap := range gaps {
			select {
			case <-time.After(gap * time.Second):
			case <-t.Context().Done():
				return
			}
			mu.Lock()
			base = bases[k+1]
			mu.Unlock()
			move(bases[k+1])
			signals <- struct{}{}
		}
	}()

	var unjudged [][]int
	// heldAdmitting counts the passes that admitted while the origin held one of their fetches.
	heldAdmitting := 0
passes:
	for pass := 1; ; pass++ {
		// A pass waits for a move since the last one, and none comes once the mover is done.
		select {
		case <-signals:
		case <-moved:
			select {
			case <-signals:
			default:
				break passes
			}
		}
		for len(signals) > 0 {
			<-signals
		}
		mu.Lock()
		admissions, judged = nil, map[int]bool{}
		mu.Unlock()
		before, heldBefore := answered.Load(), origin.Held()
		started := time.Now()
		done := make(chan struct{})
		go func() {
			defer close(done)
			h.Pass()
			mu.Lock()
			passBase = ""
			mu.Unlock()
		}()
		timedOut := false
		select {
		case <-done:
		case <-time.After(passBound):
			timedOut = true
			h.Clock.Advance(5 * time.Minute)
			<-done
		}
		held := origin.Held() - heldBefore
		took := time.Since(started)
		mu.Lock()
		admitted := numbers(admissions)
		var missing []int
		for n := 1; n <= open; n++ {
			if !judged[n] {
				missing = append(missing, n)
			}
		}
		mu.Unlock()
		unjudged = append(unjudged, missing)
		if got := answered.Load() - before; got == 0 || !slices.Contains(admitted, top) {
			t.Fatalf("pass %d answered %d questions and admitted %d pull requests %v while the origin held %d of its fetches (ended at its deadline: %t, after %v), want answers and the top-ranked ready #%d among those admitted",
				pass, got, len(admitted), admitted, held, timedOut, took, top)
		}
		if timedOut {
			t.Fatalf("pass %d did not end by itself within %v", pass, passBound)
		}
		if held > 0 {
			heldAdmitting++
		}
		t.Logf("pass %d: took %v, answered %d questions, admitted %d pull requests while the origin held %d of its fetches, left %d subjects not judged", pass, took, answered.Load()-before, len(admitted), held, len(missing))
		if pass >= 2 {
			for _, n := range unjudged[pass-2] {
				if slices.Contains(missing, n) {
					t.Fatalf("#%d was judged in neither pass %d nor pass %d", n, pass-1, pass)
				}
			}
		}
		h.Clock.Advance(time.Second)
	}
	mu.Lock()
	overlapped := receivedNewBaseDuringPass
	mu.Unlock()
	if !overlapped {
		t.Fatal("the conflict worker received no newer-base request during an evaluator pass")
	}
	if heldAdmitting == 0 {
		t.Fatal("no pass admitted while the origin held one of its fetches: no pass's question shared a stalled merge")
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
