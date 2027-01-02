package mergewindow_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

func newStillVerdictRig(t *testing.T) *verdictRig {
	t.Helper()
	r := newVerdictRig(t)
	r.h.Clock = clocktest.New(r.h.Clock.Now().UTC().Truncate(time.Microsecond))
	r.h.Evaluator.Clock = r.h.Clock
	return r
}

// TestMergeWindowJudgesAgainAfterAFailedReadOfAnIssuesResults: #1 and #2 change one file, #1 ranks
// first and its issue's results do not pass, #3 conflicts with neither, and no input of the window
// changes. While the read of those results fails, #2 is not judged and #3 is free, and each pass is
// due a longer time after the one before it, 5 s at first and a minute at most. The first pass
// after the read works frees #2, and sets no retry. It fails where a failed read of the results sets
// no retry, and where a completed pass forgets how many reads failed.
func TestMergeWindowJudgesAgainAfterAFailedReadOfAnIssuesResults(t *testing.T) {
	t.Parallel()
	r := newStillVerdictRig(t)
	r.issue("ACME-1", "ACME", 1, "A")
	r.issue("ACME-2", "ACME", 2, "M")
	r.issue("ACME-3", "ACME", 3, "S")
	r.open(1, "ACME-1", true, "s.txt")
	r.open(2, "ACME-2", true, "s.txt")
	r.open(3, "ACME-3", true, "c.txt")
	r.results.fail("ACME-1")
	r.results.unreadable("ACME-1")
	r.h.Reconcile()
	for pass, want := range []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 40 * time.Second, time.Minute, time.Minute} {
		next, judged := r.h.Pass(), r.judgements()
		if judged != pass+1 {
			t.Fatalf("after pass %d the window judged %d times, want one judgement for each due pass", pass+1, judged)
		}
		if v, ok := r.verdict(t, 2); !ok || v.Kind != mergewindow.NotJudged {
			t.Fatalf("pass %d with #1's results unread: #2's verdict is %+v (judged %t), want not judged", pass+1, v, ok)
		}
		r.requireFree(t, fmt.Sprintf("pass %d with #1's results unread", pass+1), 3)
		if wait := next.Sub(r.h.Clock.Now()); wait != want {
			t.Fatalf("pass %d is due again in %s, want %s", pass+1, wait, want)
		}
		r.h.Clock.Advance(want)
	}
	r.results.readable("ACME-1")
	next := r.h.Pass()
	r.requireFree(t, "the due pass once #1's results are read again", 2)
	if !next.IsZero() && next.Sub(r.h.Clock.Now()) <= time.Minute {
		t.Fatalf("with every result read the next pass is due in %s, want no retry", next.Sub(r.h.Clock.Now()))
	}
}

// TestMergeWindowCountsTheUnreadResultsWaitFromTheEndOfAPass: #1 and #2 change one file, the read of
// #1's results fails, and so does the conflict worker, which takes longer than the longest wait. The
// next pass is due 5 s after that pass ends. Counted from its start, the stored time is already past.
func TestMergeWindowCountsTheUnreadResultsWaitFromTheEndOfAPass(t *testing.T) {
	t.Parallel()
	r := newStillVerdictRig(t)
	r.issue("ACME-1", "ACME", 1, "A")
	r.issue("ACME-2", "ACME", 2, "M")
	r.open(1, "ACME-1", true, "s.txt")
	r.open(2, "ACME-2", true, "s.txt")
	r.results.unreadable("ACME-1")
	r.h.Reconcile()
	var slow sync.Once
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		slow.Do(func() { r.h.Clock.Advance(65 * time.Second) })
		http.Error(w, "the worker failed", http.StatusBadGateway)
	}))
	t.Cleanup(server.Close)
	r.h.Evaluator.Worker = conflicts.NewClient(server.URL, server.Client())
	started := r.h.Clock.Now()
	next := r.h.Pass()
	ended := r.h.Clock.Now()
	if ended.Sub(started) < 65*time.Second {
		t.Fatalf("precondition: the pass took %s, want the worker's 65 s", ended.Sub(started))
	}
	retryAt, _, _ := mintState(t, r.h)
	if retryAt == nil {
		t.Fatal("the pass stored no retry time")
	}
	for what, due := range map[string]time.Time{"the pass's answer": next, "the stored retry time": *retryAt} {
		if wait := due.Sub(ended); wait != 5*time.Second {
			t.Errorf("%s is %s after the pass ended, want 5s", what, wait)
		}
	}
}

// TestMergeWindowJudgesNoCompletedInputInsideAMintHold: another process's refused mint holds the
// check token until a stored time. A process with no token mints nothing and judges nothing before
// it, neither for a completed input whose retry is due nor for one with undecided journal rows, and
// does both at that time. It fills a new journal row of an input that is decided inside the hold.
func TestMergeWindowJudgesNoCompletedInputInsideAMintHold(t *testing.T) {
	t.Parallel()
	newRow := func(r *verdictRig) {
		r.h.Exec(`update merge_window_events set decided_at = null where id = (select max(id) from merge_window_events where repo = $1)`, mergewindowtest.Repo)
	}
	for name, row := range map[string]struct {
		complete, again func(*verdictRig)
		fills           bool
	}{
		"retry due and a new row of a decided input": {
			complete: func(r *verdictRig) { r.results.unreadable("ACME-1") },
			again: func(r *verdictRig) {
				r.h.Clock.Advance(6 * time.Second)
				newRow(r)
			},
			fills: true,
		},
		"undecided rows": {
			complete: func(*verdictRig) {},
			again: func(r *verdictRig) {
				r.h.Exec(`update merge_window_events set decided_at = null where repo = $1`, mergewindowtest.Repo)
				r.h.Exec(`delete from merge_window_decision_inputs where repo = $1`, mergewindowtest.Repo)
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newStillVerdictRig(t)
			r.issue("ACME-1", "ACME", 1, "A")
			r.issue("ACME-2", "ACME", 2, "M")
			r.issue("ACME-3", "ACME", 3, "S")
			r.open(1, "ACME-1", true, "a.txt")
			r.pass(true)
			process := func() *mergewindow.Evaluator {
				e := replica(r.h.Evaluator)
				e.Bot, e.ClaimRepos, e.OnEvaluation = r.h.Evaluator.Bot, r.h.Evaluator.ClaimRepos, r.h.Evaluator.OnEvaluation
				return e
			}
			r.open(2, "ACME-2", true, "b.txt")
			r.h.Reconcile()
			r.h.GitHub.RefuseCheckMintsAfter(mergewindowtest.Repo, http.StatusTooManyRequests, 2*time.Minute, 1)
			process().Pass(t.Context())
			_, hold, _ := mintState(t, r.h)
			if hold == nil || hold.Before(r.h.Clock.Now().Add(time.Minute)) {
				t.Fatalf("precondition: the refused mint stored the hold %v, want one two minutes ahead", hold)
			}
			row.complete(r)
			r.open(3, "ACME-3", true, "c.txt")
			r.pass(true)
			var completed, pending string
			if err := r.h.Store.Pool.QueryRow(t.Context(), `select completed, pending from merge_window_passes where repo = $1`,
				mergewindowtest.Repo).Scan(&completed, &pending); err != nil || completed == "" || pending != "" {
				t.Fatalf("precondition: the process with a token completed %q with %q pending, %v; want a completed input", completed, pending, err)
			}
			row.again(r)
			other, mints, judged := process(), r.h.GitHub.CheckMints(mergewindowtest.Repo), r.judgements()
			next := other.Pass(t.Context())
			if got := r.h.GitHub.CheckMints(mergewindowtest.Repo) - mints; got != 0 || r.judgements() != judged {
				t.Fatalf("inside the hold a process with no token minted %d times and judged %d times, want neither", got, r.judgements()-judged)
			}
			if !next.Equal(*hold) {
				t.Fatalf("the held process's next pass is at %s, want the hold's end %s", next, *hold)
			}
			var undecided int
			if err := r.h.Store.Pool.QueryRow(t.Context(), `select count(*) from merge_window_events where repo = $1 and decided_at is null`,
				mergewindowtest.Repo).Scan(&undecided); err != nil || row.fills && undecided != 0 {
				t.Fatalf("inside the hold %d journal rows of a decided input are undecided, %v; want each filled from the recorded decisions", undecided, err)
			}
			r.h.Clock.Set(*hold)
			other.Pass(t.Context())
			if got := r.h.GitHub.CheckMints(mergewindowtest.Repo) - mints; got != 1 || r.judgements() != judged+1 {
				t.Fatalf("at the hold's end the process minted %d times and judged %d times, want one of each", got, r.judgements()-judged)
			}
		})
	}
}

// TestMergeWindowRetriesAConflictResultTheGitWorkerDidNotGive: #1's conflict with main is the git
// worker's answer, so a pass whose worker gave no verdict for #1 waits for that answer alone and is
// due again within passRetry's cap: no GitHub event brings the worker's answer. Once the worker
// answers clean, GitHub's UNKNOWN keeps nothing from #1.
func TestMergeWindowRetriesAConflictResultTheGitWorkerDidNotGive(t *testing.T) {
	t.Parallel()
	r := newStillVerdictRig(t)
	r.issue("ACME-1", "ACME", 1, "A")
	head := r.open(1, "ACME-1", true, "a.txt")
	r.h.GitHub.Edit(1, func(p *mergewindowtest.Pull) { p.Mergeable = mergewindow.MergeableUnknown })
	r.h.AnswerGit(head, conflicts.VerdictError)
	r.h.Reconcile()
	wouldTake := func() mergewindow.BotTake {
		t.Helper()
		_, snapshot := r.last(t)
		pr := snapshot.PullRequests[0]
		return r.h.Evaluator.Bot.WouldTake(t.Context(), snapshot, pr, mergewindow.BaseHeads(snapshot)[pr.BaseRef])
	}
	next := r.h.Pass()
	if got := wouldTake(); got.Take || got.Unread != "the mergeable of #1" || got.ResultsUnread {
		t.Fatalf("precondition: WouldTake = %+v, want #1 to wait for the git worker's answer alone", got)
	}
	if next.IsZero() || next.Sub(r.h.Clock.Now()) > time.Minute {
		t.Fatalf("a pass the git worker gave no verdict is due again at %s, %s from now; want a retry within a minute", next, next.Sub(r.h.Clock.Now()))
	}

	r.h.AnswerGit(head, conflicts.VerdictClean)
	r.h.Clock.Advance(time.Minute)
	r.h.Pass()
	if got := wouldTake(); !got.Take || got.Unread != "" || got.ResultsUnread {
		t.Fatalf("with GitHub UNKNOWN and git clean, WouldTake = %+v, want #1 taken with every fact read", got)
	}
}

// TestMergeWindowJudgesPastAKnownRefusalWhileMergeabilityIsUnread: #1 ranks first and changes the
// file that #2 changes, and GitHub drops its conflict result for #1, as it does at each push to the
// base. Where #1's required check failed, or its issue's results do not pass, no conflict result
// makes #1 hold, so #2 is free. The control is #1 with nothing else against it. The evaluator asks
// the merge bot about #1 only if it takes a head whose conflict result is unread for a possible
// holder, which a direct call of WouldTake cannot show.
func TestMergeWindowJudgesPastAKnownRefusalWhileMergeabilityIsUnread(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		refused func(r *verdictRig, head string)
		free    bool
	}{
		{"control: nothing else against it", func(*verdictRig, string) {}, false},
		{"its required check failed", func(r *verdictRig, head string) { r.h.Settle(1, head, "ci-ok") }, true},
		{"a result of its issue failed", func(r *verdictRig, _ string) { r.results.fail("ACME-1") }, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newStillVerdictRig(t)
			r.issue("ACME-1", "ACME", 1, "A")
			r.issue("ACME-2", "ACME", 2, "M")
			head := r.open(1, "ACME-1", true, "s.txt")
			r.h.AnswerGit(head, conflicts.VerdictError)
			r.open(2, "ACME-2", true, "s.txt")
			row.refused(r, head)
			r.h.GitHub.Edit(1, func(p *mergewindowtest.Pull) { p.Mergeable = mergewindow.MergeableUnknown })
			r.h.Reconcile()
			r.h.Pass()
			if row.free {
				r.requireFree(t, "with the git worker's conflict result for #1 unread", 2)
				return
			}
			if v, ok := r.verdict(t, 2); !ok || v.Kind != mergewindow.NotJudged || v.Asked["the git worker's conflict result for #1"] != 1 {
				t.Fatalf("#2's verdict is %+v (judged %t), want not judged, with #1 named as the one that may hold it", v, ok)
			} else if own, _ := r.verdict(t, 1); !own.AwaitsOnlyItsConflictResult() || v.AwaitsOnlyItsConflictResult() {
				t.Fatalf("the verdicts of #1 and #2 are %+v and %+v; want #1 alone to wait for its own conflict result and for nothing else", own, v)
			}
		})
	}
}
