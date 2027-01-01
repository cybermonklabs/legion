package mergebot_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// unendedRunWork is the lost work of a GitHub staging run that has no result at its test limit.
const unendedRunWork = "workflow (no result within its limit)"

// failingRunReads fails each read of the staging's runs while failing is set, as GitHub does in an
// outage, and counts the reads of each run by its id (0 for the listing of an unbound push).
type failingRunReads struct {
	mergebot.StagingReads
	mu      sync.Mutex
	failing bool
	reads   map[int64]int
}

func (f *failingRunReads) fail(failing bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failing = failing
}

func (f *failingRunReads) readsOf(run int64) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reads[run]
}

func (f *failingRunReads) failed(run int64) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads[run]++
	return f.failing
}

func (f *failingRunReads) EventRuns(ctx context.Context, repo, sha, event, ref string) ([]mergebot.StagingRun, error) {
	if f.failed(0) {
		return nil, errors.New("GitHub gave no answer to the run listing")
	}
	return f.StagingReads.EventRuns(ctx, repo, sha, event, ref)
}

func (f *failingRunReads) EventRun(ctx context.Context, repo, sha, event string, run int64) ([]mergebot.StagingRun, error) {
	if f.failed(run) {
		return nil, errors.New("GitHub gave no answer to the run read")
	}
	return f.StagingReads.EventRun(ctx, repo, sha, event, run)
}

// ageSend moves the send of push n of staging s to age before the database's now, and the push's
// last good read of its build, where it has one, with it: the bot read the build last at its send.
func (r *stagingRig) ageSend(t *testing.T, s mergebot.Staging, n int, age string) {
	t.Helper()
	if _, err := r.p.Exec(t.Context(), `update merge_bot_staging_pushes set sent_at=now()-$3::interval,
		build_read_at=case when build_read_at is not null then now()-$3::interval end where staging=$1 and n=$2`, s.ID, n, age); err != nil {
		t.Fatal(err)
	}
}

// wantWaiting fails unless the staging still waits on its first push, with no verdict and no lost
// work.
func wantWaiting(t *testing.T, r *stagingRig, when string) {
	t.Helper()
	if got := r.first(t); got.Verdict != "" || !got.EndedAt.IsZero() || len(got.Pushes) != 1 || len(got.Pushes[0].Cancelled) != 0 || len(got.Cancels) != 0 {
		t.Fatalf("%s the staging did not wait on its started test: %+v; logs %s", when, got, r.logs.String())
	}
}

// wantRanAgain fails unless the staging's first push ended with work lost and its second push, of
// reason, was sent, with no verdict.
func wantRanAgain(t *testing.T, r *stagingRig, work, reason string) {
	t.Helper()
	got := r.first(t)
	if got.Verdict != "" || !got.EndedAt.IsZero() || len(got.Pushes) != 2 || !slices.Equal(got.Pushes[0].Cancelled, []string{work}) ||
		got.Pushes[1].Reason != reason || got.Pushes[1].SentAt.IsZero() {
		t.Fatalf("the started test did not end as lost with its push run again (lost work %q, reason %q): %+v; logs %s", work, reason, got, r.logs.String())
	}
}

func buildEventsOf(t *testing.T, r *stagingRig, s mergebot.Staging, n int) []mergebot.BuildEvent {
	t.Helper()
	events, err := r.s.BuildEvents(t.Context(), stagingRepo, s.ID, n)
	if err != nil {
		t.Fatal(err)
	}
	return events
}

// sentBuildRig gives a build staging whose push was sent and whose plan Job is intended and created,
// and not yet admitted: its test has not started.
func sentBuildRig(t *testing.T) (*stagingRig, *mergebot.BuildTester, func(mergebot.Staging, *mergebot.FailedTargetsFile), mergebot.Staging) {
	t.Helper()
	r := newStagingRig(t)
	tester, finish := mergebot.NewBuildLandingRigForTest(t, r.s, nil, "//pkg:core_test")
	r.b.BuildTester, r.b.NewStagingTester = tester, mergebot.TesterBuild
	r.step(t)
	s := r.first(t)
	if s.Tester != mergebot.TesterBuild || len(s.Pushes) != 1 || s.Pushes[0].SentAt.IsZero() || s.Verdict != "" ||
		!slices.ContainsFunc(buildEventsOf(t, r, s, 1), func(e mergebot.BuildEvent) bool { return e.Kind == mergebot.BuildJobCreated }) {
		t.Fatalf("the build staging's plan Job was not created: %+v; logs %s", s, r.logs.String())
	}
	return r, tester, finish, s
}

// startedBuildRig gives a build staging whose test started: the manager admitted the plan Job of its
// sent push, and the build journal holds that admission, which a new process read.
func startedBuildRig(t *testing.T) (*stagingRig, *mergebot.BuildTester, func(mergebot.Staging, *mergebot.FailedTargetsFile), mergebot.Staging) {
	t.Helper()
	r, tester, finish, s := sentBuildRig(t)
	mergebot.AdmitBuildPlanForTest(t, tester, s)
	tester = mergebot.RestartBuildTesterForTest(t, tester)
	r.b.BuildTester = tester
	r.step(t)
	s = r.first(t)
	if s.Verdict != "" || len(s.Pushes) != 1 ||
		!slices.ContainsFunc(buildEventsOf(t, r, s, 1), func(e mergebot.BuildEvent) bool { return e.Kind == mergebot.BuildJobAdmitted }) {
		t.Fatalf("the build staging's plan Job was not admitted: %+v; logs %s", s, r.logs.String())
	}
	return r, tester, finish, s
}

// A GitHub staging run that started, and whose reads then fail at every pass, waits until its test
// limit: 30 minutes for the run to bind after its push's send, then the 6 hours after which GitHub
// stops a job on its own runners. 6 hours 29 minutes after the send it still waits; 6 hours 31
// minutes after it, the run ends as lost with no result and its push runs again at once. The bot
// then reads the lost run no more.
func TestStagingStartedGitHubRunWhoseReadsFailRunsAgainAtItsLimit(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.g.jobs[100] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, Status: "in_progress"}}
	r.step(t)
	s := r.first(t)
	if len(s.Pushes) != 1 || s.Pushes[0].Run != 100 || !s.Pushes[0].CompletedAt.IsZero() {
		t.Fatalf("the push did not bind its running run: %+v", s)
	}
	reads := &failingRunReads{StagingReads: r.g, failing: true, reads: map[int64]int{}}
	r.b.StagingGitHub = reads
	r.ageSend(t, s, 1, "6 hours 29 minutes")
	r.step(t)
	wantWaiting(t, r, "6 hours 29 minutes after the send")
	if reads.readsOf(100) == 0 || !strings.Contains(r.logs.String(), "GitHub gave no answer to the run read") {
		t.Fatalf("the bot did not read the bound run, or the read did not fail; logs %s", r.logs.String())
	}
	r.ageSend(t, s, 1, "6 hours 31 minutes")
	r.step(t)
	wantRanAgain(t, r, unendedRunWork, mergebot.PushOutsideCancel)
	before := reads.readsOf(100)
	r.step(t)
	if after := reads.readsOf(100); after != before {
		t.Fatalf("the bot read the lost run %d more times after its limit", after-before)
	}
}

// The control: a GitHub run whose reads fail until 6 hours 29 minutes after its push's send, and
// then answer that it passed, passes the staging with no second push.
func TestStagingStartedGitHubRunWhoseReadsRecoverBeforeItsLimitPasses(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.g.jobs[100] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, Status: "in_progress"}}
	r.step(t)
	s := r.first(t)
	reads := &failingRunReads{StagingReads: r.g, failing: true, reads: map[int64]int{}}
	r.b.StagingGitHub = reads
	r.ageSend(t, s, 1, "6 hours 29 minutes")
	r.step(t)
	wantWaiting(t, r, "6 hours 29 minutes after the send")
	r.g.jobs[100] = greenStagingJobs()
	reads.fail(false)
	r.step(t)
	if got := r.first(t); got.Verdict != mergebot.StagingPassed || len(got.Pushes) != 1 || len(got.Cancels) != 0 {
		t.Fatalf("a run whose reads recovered before its limit did not pass on its one push: %+v; logs %s", got, r.logs.String())
	}
}

// A build staging whose test started, the plan Job of its push admitted, and whose every read then
// fails, waits until its test limit: twice the admission limit, the deadline and two end graces,
// the plan Job's and then the part Jobs', and 30 minutes more for the verdict, 9 hours 30 minutes
// at the default limits, counted from the push's send. 9 hours 29 minutes after the send it still
// waits; 9 hours 31 minutes after it, the run ends as lost with no result, the journal records that
// result, and the push runs again at once. The reads fail because a new process has no worker
// reader, because the manager gives no answer to the read of the Job, or because no bot has a build
// tester: a bot with none counts its limit from the default limits, and records the lost run's
// result in the journal of its store.
func TestStagingStartedBuildWhoseReadsFailRunsAgainAtItsLimit(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, failure string
		break_        func(*testing.T, *mergebot.BuildTester) *mergebot.BuildTester
	}{
		{"no_worker_reader", "no worker reader", func(t *testing.T, tester *mergebot.BuildTester) *mergebot.BuildTester {
			return mergebot.RestartBuildTesterWithForTest(t, tester, func(tester *mergebot.BuildTester) { tester.Workers = nil })
		}},
		{"manager_gives_no_answer", "the manager gave no answer", func(t *testing.T, tester *mergebot.BuildTester) *mergebot.BuildTester {
			mergebot.FailBuildManagerGetsForTest(t, tester, errors.New("the manager gave no answer"))
			return mergebot.RestartBuildTesterWithForTest(t, tester, nil)
		}},
		{"no_build_tester", "the bot has no build-service tester", func(*testing.T, *mergebot.BuildTester) *mergebot.BuildTester {
			return nil
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, tester, _, s := startedBuildRig(t)
			r.b.BuildTester = row.break_(t, tester)
			r.ageSend(t, s, 1, "9 hours 29 minutes")
			r.step(t)
			wantWaiting(t, r, "9 hours 29 minutes after the send")
			if !strings.Contains(r.logs.String(), row.failure) {
				t.Fatalf("the build read did not fail with %q; logs %s", row.failure, r.logs.String())
			}
			r.ageSend(t, s, 1, "9 hours 31 minutes")
			r.step(t)
			wantRanAgain(t, r, mergebot.BuildServiceWork, mergebot.PushRunsAgain)
			events := buildEventsOf(t, r, s, 1)
			if !slices.ContainsFunc(events, func(e mergebot.BuildEvent) bool { return e.Kind == mergebot.BuildResult && e.Result == "none" }) {
				t.Fatalf("the journal holds no result of the lost run: %+v", events)
			}
			r.step(t)
			if again := buildEventsOf(t, r, s, 1); len(again) != len(events) {
				t.Fatalf("the bot went on with the lost run after its limit: %+v", again[len(events):])
			}
		})
	}
}

// The control: a build staging whose manager gives no answer to the read of the Job until 9 hours
// 29 minutes after its push's send, and then answers, runs its build to the end and passes on its
// one push.
func TestStagingStartedBuildWhoseReadsRecoverBeforeItsLimitPasses(t *testing.T) {
	t.Parallel()
	r, tester, finish, s := startedBuildRig(t)
	mergebot.FailBuildManagerGetsForTest(t, tester, errors.New("the manager gave no answer"))
	r.b.BuildTester = mergebot.RestartBuildTesterWithForTest(t, tester, nil)
	r.ageSend(t, s, 1, "9 hours 29 minutes")
	r.step(t)
	wantWaiting(t, r, "9 hours 29 minutes after the send")
	if !strings.Contains(r.logs.String(), "the manager gave no answer") {
		t.Fatalf("the manager read did not fail; logs %s", r.logs.String())
	}
	mergebot.FailBuildManagerGetsForTest(t, r.b.BuildTester, nil)
	finish(r.first(t), nil)
	r.step(t)
	if got := r.first(t); got.Verdict != mergebot.StagingPassed || len(got.Pushes) != 1 || len(got.Cancels) != 0 {
		t.Fatalf("a build whose reads recovered before its limit did not pass on its one push: %+v; logs %s", got, r.logs.String())
	}
}

// The control: a good build that runs for hours, its reads answering, is not ended 9 hours 29
// minutes after its push's send.
func TestStagingStartedBuildRunningWithinItsLimitWaits(t *testing.T) {
	t.Parallel()
	r, _, _, s := startedBuildRig(t)
	for _, age := range []string{"3 hours", "9 hours 29 minutes"} {
		r.ageSend(t, s, 1, age)
		r.step(t)
		wantWaiting(t, r, age+" after the send")
	}
}

// A build staging whose test cannot start ends stalled 30 minutes after its push's send or its last
// good read, as no bot reads its build, whatever the cause: the bot lost its build tester in a
// restart after the plan Job's intent and before its admission, or the Job template does not
// decode, so no Job is created.
func TestStagingBuildWhoseTestCannotStartStalls(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		start func(*testing.T) (*stagingRig, mergebot.Staging)
	}{
		{"no_build_tester_after_a_restart", func(t *testing.T) (*stagingRig, mergebot.Staging) {
			r, _, _, s := sentBuildRig(t)
			r.b.BuildTester = nil
			return r, s
		}},
		{"job_template_does_not_decode", func(t *testing.T) (*stagingRig, mergebot.Staging) {
			r := newStagingRig(t)
			tester, _ := mergebot.NewBuildLandingRigForTest(t, r.s, nil, "//pkg:core_test")
			tester = mergebot.RestartBuildTesterWithForTest(t, tester, func(tester *mergebot.BuildTester) {
				tester.Settings.NativeJob = json.RawMessage(`[]`)
			})
			r.b.BuildTester, r.b.NewStagingTester = tester, mergebot.TesterBuild
			r.step(t)
			s := r.first(t)
			if len(s.Pushes) != 1 || s.Pushes[0].SentAt.IsZero() || len(buildEventsOf(t, r, s, 1)) != 0 {
				t.Fatalf("the push was not sent, or a Job of an undecodable template was written: %+v; logs %s", s, r.logs.String())
			}
			return r, s
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, s := row.start(t)
			r.ageSend(t, s, 1, "29 minutes")
			r.step(t)
			wantWaiting(t, r, "29 minutes after the send")
			r.ageSend(t, s, 1, "31 minutes")
			r.step(t)
			if got := r.first(t); got.Verdict != mergebot.StagingStalled || len(got.Pushes) != 1 {
				t.Fatalf("31 minutes after the send the staging did not stall: %+v; logs %s", got, r.logs.String())
			}
		})
	}
}
