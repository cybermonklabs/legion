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
	"github.com/sjawhar/envoy/internal/testwait"
)

func logGitStats(t *testing.T, worker http.Handler, when string) {
	stats, ok := conflicts.Stats(worker, mergewindowtest.Repo)
	if !ok {
		t.Logf("GITSTATS %s: no repository", when)
		return
	}
	type row struct {
		name string
		s    conflicts.GitCommandStats
	}
	var rows []row
	var calls int64
	var seconds float64
	for name, s := range stats.Git {
		rows = append(rows, row{name, s})
		calls += s.Calls
		seconds += s.Seconds
	}
	slices.SortFunc(rows, func(a, b row) int { return int(b.s.Seconds*1000) - int(a.s.Seconds*1000) })
	var b strings.Builder
	fmt.Fprintf(&b, "GITSTATS %s: %d calls, %.1f s of git in all\n", when, calls, seconds)
	for _, r := range rows {
		fmt.Fprintf(&b, "  %-24s calls=%-8d seconds=%.2f\n", r.name, r.s.Calls, r.s.Seconds)
	}
	t.Log(b.String())
}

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
// each base. The base moves 11 times, 9 to 25 s apart on the evaluator's clock, as it moved from
// 23:12:36Z to 23:14:37Z. The worker reads the origin over http. The first lazy fetch of each
// base's contents, the one the step-2 merge of that base with a member in flight starts, which
// every subject's question about that member shares, the origin holds and answers nothing to.
// During each pass but the last, once the origin holds that fetch and a conflict request of the
// pass waits in the worker with answers still to work out, holding no lock of the repository
// (conflicts.PauseConflictWork), a request at the next base goes to the real conflict worker, as
// the forward-merge request did at 23:13:46Z, and the worker must install the new base while that
// request waits. Each pass must end by itself, before its deadline on the evaluator's clock, with
// answers, and admit the top-ranked ready pull request, and every subject must be judged in one of
// any two passes in a row. No wall clock bounds a pass: the test moves the evaluator's clock to the
// deadline only once testwait.Context gives up, 30 s before the test binary's deadline. With no
// stall bound and no deadline, the first pass waits on the held fetch to its deadline and admits
// none.
func TestTheWindowKeepsAdmittingWhileTheBaseMovesAndFetchesStall(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	tTest := time.Now()
	const (
		inFlight = 2
		holders  = 14
		open     = 1026
	)
	gaps := []time.Duration{9, 10, 12, 9, 14, 25, 10, 11, 12, 9}
	tFix := time.Now()
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	o := h.Origin
	work := h.Work()
	t.Logf("PHASE harness+clone: %v", time.Since(tFix))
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
	tImp := time.Now()
	shas := o.Import(t, work, commits...)
	t.Logf("PHASE import %d commits: %v", len(commits), time.Since(tImp))
	tPush := time.Now()
	o.Push(t, work, shas...)
	t.Logf("PHASE push: %v", time.Since(tPush))
	bases, heads := shas[1:len(gaps)+2], shas[len(gaps)+2:]
	origin := o.ServeStalling(t)
	holding := make([]<-chan struct{}, len(bases))
	for k, base := range bases {
		holding[k] = origin.HoldOnce(o.Git(t, work, "rev-parse", base+":churn.txt"))
	}

	worker := conflicts.NewHandler(t.TempDir(), origin.URL, 16)
	if err := conflicts.SetStallBound(worker, time.Second); err != nil {
		t.Fatal(err)
	}
	baseMoves := func() []conflicts.BaseMove {
		stats, _ := conflicts.Stats(worker, mergewindowtest.Repo)
		return stats.BaseMoves
	}
	testEnd := t.Context()
	var mu sync.Mutex
	var pausing *pausedWork
	movedUnder := map[string]bool{}
	if err := conflicts.PauseConflictWork(worker, func(req conflicts.Request, pending int) {
		mu.Lock()
		p := pausing
		if p == nil || req.Base != p.base || pending == 0 {
			mu.Unlock()
			return
		}
		pausing = nil
		mu.Unlock()
		entered := len(baseMoves())
		close(p.paused)
		select {
		case <-p.release:
		case <-testEnd.Done():
		}
		if len(baseMoves()) > entered {
			mu.Lock()
			movedUnder[req.Base] = true
			mu.Unlock()
		}
	}); err != nil {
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
	base := bases[0]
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
		return snapshot(base), nil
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
	moverServer := httptest.NewServer(worker)
	t.Cleanup(moverServer.Close)
	mover := conflicts.NewClient(moverServer.URL, moverServer.Client())
	move := func(at string) <-chan struct{} {
		moved := make(chan struct{})
		go func() {
			defer close(moved)
			_, _ = mover.Conflicts(t.Context(), conflicts.Request{Repo: mergewindowtest.Repo, Base: at,
				Questions: []conflicts.Question{{Head: heads[0], Protected: heads[top-1]}}})
		}()
		return moved
	}
	giveUp := testwait.Context(t)
	bothBefore := func(a, b, end <-chan struct{}) bool {
		for a != nil || b != nil {
			select {
			case <-a:
				a = nil
			case <-b:
				b = nil
			case <-end:
				return false
			case <-giveUp.Done():
				return false
			}
		}
		return true
	}
	installed := 0
	awaitInstalled := func(moved <-chan struct{}, at int) {
		select {
		case <-moved:
		case <-giveUp.Done():
			t.Fatalf("the request at base %d did not end before the test's deadline", at)
		}
		if moves := baseMoves(); len(moves) != installed+1 || moves[installed].Error != "" {
			t.Fatalf("after the request at base %d the worker records the base moves %+v, want %d, the last with no error", at, moves, installed+1)
		}
		installed++
	}
	tWarm := time.Now()
	awaitInstalled(move(bases[0]), 1)
	t.Logf("PHASE warm-up first base: %v", time.Since(tWarm))

	var unjudged [][]int
	heldAdmitting := 0
	for pass := 1; pass <= len(bases); pass++ {
		var p *pausedWork
		if pass < len(bases) {
			p = &pausedWork{base: bases[pass-1], paused: make(chan struct{}), release: make(chan struct{})}
		}
		mu.Lock()
		base = bases[pass-1]
		admissions, judged = nil, map[int]bool{}
		pausing = p
		mu.Unlock()
		before, heldBefore := answered.Load(), origin.Held()
		started := time.Now()
		done := make(chan struct{})
		go func() {
			defer close(done)
			h.Pass()
		}()
		var moved <-chan struct{}
		tBoth := time.Now()
		var dBoth, dMove time.Duration
		if p != nil {
			if bothBefore(holding[pass-1], p.paused, done) {
				dBoth = time.Since(tBoth)
				tMove := time.Now()
				moved = move(bases[pass])
				select {
				case <-moved:
				case <-giveUp.Done():
				}
				dMove = time.Since(tMove)
			}
			close(p.release)
		}
		tRest := time.Now()
		timedOut := false
		select {
		case <-done:
		case <-giveUp.Done():
			timedOut = true
			h.Clock.Advance(5 * time.Minute)
			<-done
		}
		held := origin.Held() - heldBefore
		took := time.Since(started)
		t.Logf("PHASE pass %d: total %v, bothBefore %v, move %v, rest-of-pass-after-release %v", pass, took, dBoth, dMove, time.Since(tRest))
		logGitStats(t, worker, fmt.Sprintf("after pass %d", pass))
		mu.Lock()
		pausing = nil
		admitted := numbers(admissions)
		movedDuring := movedUnder[base]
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
			t.Fatalf("pass %d did not end by itself before the test's deadline: it waited for its own deadline on the evaluator's clock", pass)
		}
		if pass < len(bases) {
			if moved == nil {
				t.Fatalf("pass %d ended before the origin held its lazy fetch of base %d's contents while one of its conflict requests waited with answers to work out", pass, pass)
			}
			tAwait := time.Now()
			awaitInstalled(moved, pass+1)
			t.Logf("PHASE pass %d awaitInstalled: %v", pass, time.Since(tAwait))
		}
		if held > 0 {
			heldAdmitting++
		}
		t.Logf("pass %d: took %v, answered %d questions, admitted %d pull requests while the origin held %d of its fetches, left %d subjects not judged, the worker installed the next base while one of its conflict requests waited with answers to work out: %t", pass, took, answered.Load()-before, len(admitted), held, len(missing), movedDuring)
		if pass >= 2 {
			for _, n := range unjudged[pass-2] {
				if slices.Contains(missing, n) {
					t.Fatalf("#%d was judged in neither pass %d nor pass %d", n, pass-1, pass)
				}
			}
		}
		if pass < len(bases) {
			h.Clock.Advance(gaps[pass-1] * time.Second)
		}
	}
	moved := 0
	mu.Lock()
	for _, b := range bases[:len(bases)-1] {
		if movedUnder[b] {
			moved++
		}
	}
	mu.Unlock()
	if moved != len(bases)-1 {
		t.Fatalf("%d of the %d base moves were installed in the conflict worker while a conflict request of the pass at the older base waited there with answers still to work out, want every one", moved, len(bases)-1)
	}
	logGitStats(t, worker, "end of test")
	t.Logf("PHASE whole test body: %v", time.Since(tTest))
	if heldAdmitting == 0 {
		t.Fatal("no pass admitted while the origin held one of its fetches: no pass's question shared a stalled merge")
	}
}

func numbers(admissions []mergewindow.Admission) []int {
	var out []int
	for _, a := range admissions {
		out = append(out, a.Number)
	}
	return out
}

type pausedWork struct {
	base    string
	paused  chan struct{}
	release chan struct{}
}
