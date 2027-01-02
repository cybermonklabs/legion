package delivery

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

func requiredChecksReconcile(t *testing.T) (*WindowReconcile, *windowTestGitHub) {
	t.Helper()
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	fake.readinessBranchRules = []any{readinessBranchRule("ci-ok")}
	primeReadiness(t, r)
	return r, fake
}

type requiredCheckAnswer struct {
	Ready        bool
	Failed, Fact string
}

func wantRequiredChecks(t *testing.T, r *WindowReconcile, want requiredCheckAnswer, when string) {
	t.Helper()
	p, got := readinessSnapshotOfSeven(t, t.Context(), r)
	if answer := (requiredCheckAnswer{got.Ready, got.Failed, got.Fact}); answer != want {
		encoded, _ := json.Marshal(p.GitHubReadiness)
		t.Fatalf("%s, #7 reads %+v (%s), want %+v; its facts: %s", when, answer, got.Reason, want, encoded)
	}
}

var (
	requiredPassed = requiredCheckAnswer{Ready: true}
	requiredFailed = requiredCheckAnswer{Failed: "ci-ok"}
	requiredUnread = requiredCheckAnswer{Fact: mergewindow.UnreadChecks}
)

// The stand-in for GitHub fails the test on a query that asks for checks, so the sweep and the
// decision both work without one. What decides is the CI record as it is when the window decides:
// after the sweep only deliveries come, and GitHub is asked nothing more.
func TestTheReadinessSweepAsksGitHubForNoChecks(t *testing.T) {
	t.Parallel()
	const head, merge = "head-7", "test-merge"
	passed := readinessRun(head, "ci-ok", 11, "success")
	for _, row := range []struct {
		name string
		seed func(*cieventstest.Writer)
		want requiredCheckAnswer
	}{
		{"its head passed and the record does not know the test merge commit", func(w *cieventstest.Writer) { w.Head(passed) }, requiredPassed},
		{"its head and its test merge commit passed", func(w *cieventstest.Writer) {
			w.Head(passed, readinessRun(merge, "ci-ok", 12, "success"))
		}, requiredPassed},
		{"its head failed", func(w *cieventstest.Writer) { w.Head(readinessRun(head, "ci-ok", 11, "failure")) }, requiredFailed},
		{"its test merge commit failed", func(w *cieventstest.Writer) {
			w.Head(passed, readinessRun(merge, "ci-ok", 12, "failure"))
		}, requiredFailed},
		{"the record has a gap at its head", func(w *cieventstest.Writer) {
			w.Runs(passed)
			w.Suite(cieventstest.Suite{Repo: passed.Repo, SHA: head, ID: passed.SuiteID, Count: 1, NoWorkflowRun: true})
		}, requiredUnread},
		{"the record has a gap at its test merge commit", func(w *cieventstest.Writer) {
			at := readinessRun(merge, "ci-ok", 12, "success")
			w.Head(passed)
			w.Runs(at)
			w.Suite(cieventstest.Suite{Repo: at.Repo, SHA: merge, ID: at.SuiteID, Count: 1, NoWorkflowRun: true})
		}, requiredUnread},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, fake := requiredChecksReconcile(t)
			wantRequiredChecks(t, r, requiredUnread, "before the record knows its head")
			asked := fake.requests.Load()
			row.seed(cieventstest.New(t, r.pool))
			wantRequiredChecks(t, r, row.want, "once "+row.name)
			if again := fake.requests.Load(); again != asked {
				t.Errorf("GitHub was asked %d times after the sweep, want none", again-asked)
			}
		})
	}
}

// The window stores its view of a head when the head's events come, and the serving can start or end
// at any time after that. A stored view counts from the moment the lane serves until the serving
// ends, with no event and no read of the head between.
func TestTheWindowsStoredViewFollowsTheServing(t *testing.T) {
	t.Parallel()
	r, _ := requiredChecksReconcile(t)
	recordReadinessChecks(t, r.pool, readinessRun("head-7", "ci-ok", 11, "success"))
	serve := func(on bool) {
		t.Helper()
		if _, err := r.pool.Exec(t.Context(), `update ci_lane_controls set serving = $1`, on); err != nil {
			t.Fatal(err)
		}
	}
	wantCounted := func(want bool, when string) {
		t.Helper()
		p, _ := readinessSnapshotOfSeven(t, t.Context(), r)
		unread, passed := slices.Contains(p.Unread, mergewindow.UnreadChecks), slices.Contains(p.SuccessfulChecks, "ci-ok")
		if passed != want || unread == want {
			t.Errorf("%s: ci-ok counts as passed = %t and the checks read unread = %t, want %t and %t", when, passed, unread, want, !want)
		}
	}
	serve(false)
	if err := (CIWindow{Repos: []string{"acme/widgets"}}).RecordHead(t.Context(), r.pool, cievents.StoreReader{Queryer: r.pool}, "acme/widgets", "head-7"); err != nil {
		t.Fatal(err)
	}
	wantCounted(false, "before the lane serves")
	serve(true)
	wantCounted(true, "once the lane serves")
	serve(false)
	wantCounted(false, "after the serving ended")
}

// Each state of the lane other than a serving one leaves every required check unread, and the same
// commit is ready again when the lane serves.
func TestALaneThatDoesNotServeReadsUnread(t *testing.T) {
	t.Parallel()
	const activate = `insert into ci_lane_controls (generation, op, id, digest, recorded_at, stream_epoch, stream_seq, delivery, control, backfill_completed_at)
		select 1, 'activate', 'first', 'first', '2000-01-01T00:00:00Z', 0, 0, 'lane-control:1:first', '{}', `
	for _, row := range []struct {
		name, state, serve, reason string
	}{
		{"nobody activated it", ``, ``, cievents.GapLaneNotActive},
		{"its backfill has not ended", activate + `null`, ``, cievents.GapLaneNotServing},
		{"nobody has served it", activate + `now()`, `update ci_lane_controls set serving = true`, cievents.GapLaneNotServing},
		{"it is suspended after it served", activate + `now(); update ci_lane_controls set serving = true;
			insert into ci_lane_controls (generation, op, id, digest, recorded_at, stream_epoch, stream_seq, delivery, control)
			values (2, 'suspend', 'second', 'second', now(), 0, 2, 'lane-control:2:second', '{}')`, ``, cievents.GapLaneSuspended},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, _ := requiredChecksReconcile(t)
			recordReadinessChecks(t, r.pool, readinessRun("head-7", "ci-ok", 11, "success"))
			wantRequiredChecks(t, r, requiredPassed, "while the lane serves")
			if _, err := r.pool.Exec(t.Context(), `delete from ci_lane_controls`); err != nil {
				t.Fatal(err)
			}
			if row.state != "" {
				if _, err := r.pool.Exec(t.Context(), row.state); err != nil {
					t.Fatal(err)
				}
			}
			head, err := cievents.Read(t.Context(), r.pool, "acme/widgets", "head-7")
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(head.Missing, cievents.Gap{Reason: row.reason}) {
				t.Errorf("the head's gaps = %+v, want %s among them", head.Missing, row.reason)
			}
			wantRequiredChecks(t, r, requiredUnread, "while "+row.name)
			if row.serve == "" {
				return
			}
			if _, err := r.pool.Exec(t.Context(), row.serve); err != nil {
				t.Fatal(err)
			}
			wantRequiredChecks(t, r, requiredPassed, "once the lane serves")
		})
	}
}

// A suite's own completion comes last, so a required check decides while the rest of its workflow
// runs: a failure refuses at once and a pass counts. A run of an earlier attempt than the suite's
// newest decides nothing, and a re-run of only the failed jobs leaves the jobs that passed placed in
// the first attempt until GitHub sends their runs of the second.
func TestARequiredCheckOfARunningSuite(t *testing.T) {
	t.Parallel()
	const head, suite, workflowRun = "head-7", 70, 71
	run := func(id int64, name, conclusion string) cieventstest.Run {
		run := readinessRun(head, name, id, conclusion)
		run.SuiteID = suite
		return run
	}
	started := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	attempt := func(number int, status string) cieventstest.Attempt {
		return cieventstest.Attempt{Repo: "acme/widgets", SHA: head, SuiteID: suite, RunID: workflowRun, Number: number, Status: status,
			StartedAt: started.Add(time.Duration(number) * 10 * time.Minute)}
	}
	running := requiredCheckAnswer{Failed: "ci-ok"}
	for _, row := range []struct {
		name   string
		seed   func(*cieventstest.Writer)
		want   requiredCheckAnswer
		reason string
	}{
		{"it failed while its workflow runs", func(w *cieventstest.Writer) {
			w.Attempts(attempt(1, "in_progress"))
			w.Runs(run(11, "ci-ok", "failure"), run(12, "lint", ""))
		}, requiredFailed, "the required check ci-ok has no passing run"},
		{"it passed while its workflow runs", func(w *cieventstest.Writer) {
			w.Attempts(attempt(1, "in_progress"))
			w.Runs(run(11, "ci-ok", "success"), run(12, "lint", ""))
		}, requiredPassed, ""},
		{"it passed in an earlier attempt than the suite's newest", func(w *cieventstest.Writer) {
			w.Attempts(attempt(1, "completed"), attempt(2, "in_progress"))
			w.Runs(run(11, "ci-ok", "success"), run(12, "lint", "failure"))
			w.Place("acme/widgets", head, workflowRun, 1, 11, 12)
		}, running, "the required check ci-ok is still running"},
		{"a re-run of the failed jobs brought its new run and has not ended it", func(w *cieventstest.Writer) {
			w.Attempts(attempt(1, "completed"), attempt(2, "in_progress"))
			w.Runs(run(11, "ci-ok", "success"), run(12, "lint", "failure"), run(21, "ci-ok", ""), run(22, "lint", "success"))
			w.Place("acme/widgets", head, workflowRun, 1, 11, 12)
			w.Place("acme/widgets", head, workflowRun, 2, 22)
		}, running, "the required check ci-ok is still running"},
		{"a re-run of the failed jobs ended its new run", func(w *cieventstest.Writer) {
			w.Attempts(attempt(1, "completed"), attempt(2, "in_progress"))
			w.Runs(run(11, "ci-ok", "failure"), run(21, "ci-ok", "success"), run(23, "deploy", ""))
			w.Place("acme/widgets", head, workflowRun, 1, 11)
			w.Place("acme/widgets", head, workflowRun, 2, 21)
		}, requiredPassed, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, _ := requiredChecksReconcile(t)
			row.seed(cieventstest.New(t, r.pool))
			wantRequiredChecks(t, r, row.want, "once "+row.name)
			if _, got := readinessSnapshotOfSeven(t, t.Context(), r); got.Reason != row.reason {
				t.Errorf("the reason reads %q, want %q", got.Reason, row.reason)
			}
		})
	}
}

// A server of the release before this one decides by the two sets stored in github_readiness. They
// are complete in a row this release writes, and follow a check that turns red with no read of
// GitHub between.
func TestTheStoredChecksOfAnOlderServerFollowTheRecord(t *testing.T) {
	t.Parallel()
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	fake.readinessBranchRules = []any{readinessBranchRule("ci-ok")}
	recordReadinessChecks(t, r.pool, readinessRun("head-7", "ci-ok", 11, "success"))
	primeReadiness(t, r)
	stored := func() mergewindow.Readiness {
		t.Helper()
		var o mergewindow.GitHubReadiness
		if err := r.pool.QueryRow(t.Context(), `select github_readiness from pull_request_window_facts where repo = 'acme/widgets' and number = 7`).Scan(&o); err != nil {
			t.Fatal(err)
		}
		p, _ := readinessSnapshotOfSeven(t, t.Context(), r)
		p.GitHubReadiness = &o
		return mergewindow.GitHubAdmission(p, "base", mergewindow.AdmissionProducer{}, mergewindow.BranchRulesAdmission)
	}
	if got := stored(); !got.Ready {
		t.Fatalf("the sets this release stored do not admit #7: %+v", got)
	}
	recordReadinessChecks(t, r.pool, readinessRun("head-7", "ci-ok", 21, "failure"))
	if err := (CIWindow{Repos: []string{"acme/widgets"}}).RecordHead(t.Context(), r.pool, cievents.StoreReader{Queryer: r.pool}, "acme/widgets", "head-7"); err != nil {
		t.Fatal(err)
	}
	if got := stored(); got.Ready || got.Failed != "ci-ok" {
		t.Fatalf("once ci-ok turned red the stored sets answer %+v, want its refusal", got)
	}
}
