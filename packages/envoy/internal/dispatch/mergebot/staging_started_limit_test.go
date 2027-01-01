package mergebot_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// unendedRunWork is the lost work of a GitHub staging run that has no result at its test limit.
const unendedRunWork = "workflow (no result within its limit)"

// failingRunReads fails each read of the staging's runs while failing is set, as GitHub does in an
// outage, and counts the reads of each run by its id (0 for the listing of an unbound push). Where
// beforeFail is set, the first read that fails calls it first, with the run's id, as another bot's
// write between this bot's read of the staging and its act.
type failingRunReads struct {
	mergebot.StagingReads
	mu         sync.Mutex
	failing    bool
	reads      map[int64]int
	beforeFail func(run int64)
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
	f.reads[run]++
	failing, before := f.failing, f.beforeFail
	if failing {
		f.beforeFail = nil
	}
	f.mu.Unlock()
	if failing && before != nil {
		before(run)
	}
	return failing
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

// ageSendAndRead moves the send of push n of staging s to sent before the database's now, and the
// push's last good read of its build to read before it: another bot read the build then.
func (r *stagingRig) ageSendAndRead(t *testing.T, s mergebot.Staging, n int, sent, read string) {
	t.Helper()
	if _, err := r.p.Exec(t.Context(), `update merge_bot_staging_pushes set sent_at=now()-$3::interval,
		build_read_at=now()-$4::interval where staging=$1 and n=$2`, s.ID, n, sent, read); err != nil {
		t.Fatal(err)
	}
}

func (r *stagingRig) appendAgedBuildEvent(t *testing.T, e mergebot.BuildEvent, age string) {
	t.Helper()
	e.At = r.dbTimeAgo(t, age)
	payload, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.p.Exec(t.Context(), `insert into merge_bot_build_journal(repo,staging,push,kind,job,payload,recorded_at) values($1,$2,$3,$4,$5,$6,$7)`,
		e.Repo, e.Staging, e.Push, e.Kind, e.Job, payload, e.At); err != nil {
		t.Fatal(err)
	}
}

func (r *stagingRig) dbTimeAgo(t *testing.T, age string) time.Time {
	t.Helper()
	var at time.Time
	if err := r.p.QueryRow(t.Context(), `select now()-$1::interval`, age).Scan(&at); err != nil {
		t.Fatal(err)
	}
	return at.UTC()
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
	return sentBuildRigWith(t, nil)
}

// sentBuildRigWith is sentBuildRig whose tester edit edits, where it is not nil, before the tester
// creates the plan Job.
func sentBuildRigWith(t *testing.T, edit func(*mergebot.BuildTester)) (*stagingRig, *mergebot.BuildTester, func(mergebot.Staging, *mergebot.FailedTargetsFile), mergebot.Staging) {
	t.Helper()
	r := newStagingRig(t)
	tester, finish := mergebot.NewBuildLandingRigForTest(t, r.s, nil, "//pkg:core_test")
	if edit != nil {
		tester = mergebot.RestartBuildTesterWithForTest(t, tester, edit)
	}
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

// startedLongAgoBuildRig gives a build staging whose push was sent, whose journal records the
// admission of the push's plan Job admittedAgo before the database's now, on the landing fixture's
// worker ("dispatch"), and whose bot then has the build tester that broken gives, whose reads fail
// before they read the admission. edit, where it is not nil, edits the tester that creates the plan
// Job, before it creates it.
func startedLongAgoBuildRig(t *testing.T, edit func(*mergebot.BuildTester), broken func(*testing.T, *mergebot.BuildTester) *mergebot.BuildTester, admittedAgo string) (*stagingRig, mergebot.Staging) {
	t.Helper()
	r, tester, _, s := sentBuildRigWith(t, edit)
	r.b.BuildTester = broken(t, tester)
	plan := ""
	for _, e := range buildEventsOf(t, r, s, 1) {
		if e.Kind == mergebot.BuildJobIntent && e.Role == mergebot.BuildRolePlan {
			plan = e.Job
		}
	}
	if plan == "" {
		t.Fatal("the push has no plan Job intent")
	}
	if err := r.s.AppendBuildEvent(t.Context(), mergebot.BuildEvent{Repo: stagingRepo, Staging: s.ID, Push: 1,
		Kind: mergebot.BuildJobAdmitted, Job: plan, Worker: "dispatch", At: r.dbTimeAgo(t, admittedAgo)}); err != nil {
		t.Fatal(err)
	}
	return r, s
}

// noBuildTester gives the bot no build tester: each of its passes on a build staging fails.
func noBuildTester(*testing.T, *mergebot.BuildTester) *mergebot.BuildTester { return nil }

// managerGivesNoAnswer has the manager of tester answer no read of a Job, and gives the tester of a
// new process, whose first read is due.
func managerGivesNoAnswer(t *testing.T, tester *mergebot.BuildTester) *mergebot.BuildTester {
	mergebot.FailBuildManagerGetsForTest(t, tester, errors.New("the manager gave no answer"))
	return mergebot.RestartBuildTesterWithForTest(t, tester, nil)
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

// A GitHub staging push whose run the bot has not bound, and whose every run listing fails, waits
// until the same test limit as a bound run: GitHub may have started the run, and no read can tell.
// 6 hours 29 minutes after the send it still waits; 6 hours 31 minutes after it, the push ends as
// lost with no result and runs again.
func TestStagingUnboundGitHubRunWhoseListingsFailRunsAgainAtItsLimit(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.g.noRuns = true
	r.step(t)
	s := r.first(t)
	if len(s.Pushes) != 1 || s.Pushes[0].SentAt.IsZero() || s.Pushes[0].Run != 0 {
		t.Fatalf("the push was not sent with no run bound: %+v", s)
	}
	reads := &failingRunReads{StagingReads: r.g, failing: true, reads: map[int64]int{}}
	r.b.StagingGitHub = reads
	r.ageSend(t, s, 1, "6 hours 29 minutes")
	r.step(t)
	wantWaiting(t, r, "6 hours 29 minutes after the send")
	if reads.readsOf(0) == 0 || !strings.Contains(r.logs.String(), "GitHub gave no answer to the run listing") {
		t.Fatalf("the bot did not list the push's runs, or the listing did not fail; logs %s", r.logs.String())
	}
	r.ageSend(t, s, 1, "6 hours 31 minutes")
	r.step(t)
	wantRanAgain(t, r, unendedRunWork, mergebot.PushOutsideCancel)
}

// A GitHub staging run whose reads fail, and which another bot observes complete between this bot's
// read of the staging and its end of the run at the test limit, is not lost: the store refuses the
// loss of a push whose run completed, and the completed run goes on to its verdict.
func TestStagingStartedGitHubRunThatCompletesAtItsLimitIsNotLost(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.g.jobs[100] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, Status: "in_progress"}}
	r.step(t)
	s := r.first(t)
	if len(s.Pushes) != 1 || s.Pushes[0].Run != 100 || !s.Pushes[0].CompletedAt.IsZero() {
		t.Fatalf("the push did not bind its running run: %+v", s)
	}
	completed := make(chan error, 1)
	reads := &failingRunReads{StagingReads: r.g, failing: true, reads: map[int64]int{}, beforeFail: func(int64) {
		ok, err := r.s.RecordStagingCompletion(context.WithoutCancel(t.Context()), stagingRepo, s.ID, 1, 100)
		if err == nil && !ok {
			err = errors.New("the other bot's completion was not recorded")
		}
		completed <- err
	}}
	r.b.StagingGitHub = reads
	r.ageSend(t, s, 1, "6 hours 31 minutes")
	r.step(t)
	select {
	case err := <-completed:
		if err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatalf("the bot read no run at its limit; logs %s", r.logs.String())
	}
	if got := r.first(t); got.Verdict != "" || len(got.Pushes) != 1 || got.Pushes[0].CompletedAt.IsZero() ||
		len(got.Pushes[0].Cancelled) != 0 || len(got.Cancels) != 0 {
		t.Fatalf("a run another bot observed complete at its limit was lost: %+v; logs %s", got, r.logs.String())
	}
}

// A build staging whose test started, the plan Job of its push admitted right after its send, and
// whose every read then fails, waits until its test limit: twice the admission limit, the deadline and two end graces,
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
		{"manager_gives_no_answer", "the manager gave no answer", managerGivesNoAnswer},
		{"no_build_tester", "the bot has no build-service tester", noBuildTester},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, s := startedLongAgoBuildRig(t, nil, row.break_, "9 hours 30 minutes")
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

// A good build that runs for hours, its reads answering, is not ended 9 hours 29 minutes after its
// push's send, nor past its test limit: the limit ends only a test whose pass failed.
func TestStagingStartedBuildRunningWithinItsLimitWaits(t *testing.T) {
	t.Parallel()
	r, _, _, s := startedBuildRig(t)
	for _, age := range []string{"3 hours", "9 hours 29 minutes", "9 hours 31 minutes", "12 hours"} {
		r.ageSend(t, s, 1, age)
		r.step(t)
		wantWaiting(t, r, age+" after the send")
	}
}

// A build staging whose test started and whose reads fail on this bot, but which another bot read a
// minute ago (StagingPush.BuildReadAt), is not lost 9 hours 31 minutes after its send: its limit is
// also 30 minutes after the last good read of any bot. Once that read is 31 minutes old, the run
// ends.
func TestStagingStartedBuildThatAnotherBotReadsIsNotLostAtItsLimit(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		broken func(*testing.T, *mergebot.BuildTester) *mergebot.BuildTester
	}{{"manager_gives_no_answer", managerGivesNoAnswer}, {"no_build_tester", noBuildTester}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, s := startedLongAgoBuildRig(t, nil, row.broken, "9 hours 30 minutes")
			r.ageSendAndRead(t, s, 1, "9 hours 31 minutes", "1 minute")
			r.step(t)
			wantWaiting(t, r, "9 hours 31 minutes after the send and a minute after another bot's read")
			r.ageSendAndRead(t, s, 1, "9 hours 31 minutes", "31 minutes")
			r.step(t)
			wantRanAgain(t, r, mergebot.BuildServiceWork, mergebot.PushRunsAgain)
		})
	}
}

// A build staging whose journal holds a result, and whose bot has no build tester to act on it, is not lost at its test limit while the result is new: a bot with a tester
// replays it at its next pass. 30 minutes after the result no bot acted on it, and the push runs
// again at the limit; the journal keeps that result as the push's, with no result of none after it.
func TestStagingStartedBuildWhoseResultTheJournalHoldsIsLostOnlyOnceNoBotActsOnIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, recorded string
		lost           bool
	}{{"result_a_minute_old", "1 minute", false}, {"result_31_minutes_old", "31 minutes", true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, s := startedLongAgoBuildRig(t, nil, noBuildTester, "9 hours 30 minutes")
			r.appendAgedBuildEvent(t, mergebot.BuildEvent{Repo: stagingRepo, Staging: s.ID, Push: 1,
				Kind: mergebot.BuildResult, Result: "passed"}, row.recorded)
			r.ageSend(t, s, 1, "9 hours 31 minutes")
			r.step(t)
			if row.lost {
				wantRanAgain(t, r, mergebot.BuildServiceWork, mergebot.PushRunsAgain)
			} else {
				wantWaiting(t, r, "9 hours 31 minutes after the send and "+row.recorded+" after the result")
			}
			var results []string
			for _, e := range buildEventsOf(t, r, s, 1) {
				if e.Kind == mergebot.BuildResult {
					results = append(results, e.Result)
				}
			}
			if !slices.Equal(results, []string{"passed"}) {
				t.Fatalf("the journal's results of the push are %q, want the passed result alone", results)
			}
		})
	}
}

// A build staging whose reads all fail waits, past the limit counted from its push's send, for each
// Job of its journal to reach its own end: its admission, or its creation and the admission limit,
// then its deadline and its end grace, and 30 minutes more for the verdict. A Job counts with the
// limits it was created under, which a bot with no build tester reads from the journal. 9 hours 31
// minutes after the send, a plan admitted an hour ago at the default limits holds the run, and one
// admitted 3 hours 46 minutes ago does not; a plan created with a 6-hour deadline and admitted 5
// hours ago holds it on a bot with no tester, and one admitted 6 hours 46 minutes ago does not.
func TestStagingStartedBuildWaitsForEachJobsOwnLimit(t *testing.T) {
	t.Parallel()
	longDeadline := func(tester *mergebot.BuildTester) { tester.Settings.Deadline = 6 * time.Hour }
	for _, row := range []struct {
		name     string
		edit     func(*mergebot.BuildTester)
		broken   func(*testing.T, *mergebot.BuildTester) *mergebot.BuildTester
		admitted string
		lost     bool
	}{
		{"admitted_an_hour_ago", nil, managerGivesNoAnswer, "1 hour", false},
		{"admitted_3h46m_ago", nil, managerGivesNoAnswer, "3 hours 46 minutes", true},
		{"six_hour_deadline_admitted_5h_ago_no_build_tester", longDeadline, noBuildTester, "5 hours", false},
		{"six_hour_deadline_admitted_6h46m_ago_no_build_tester", longDeadline, noBuildTester, "6 hours 46 minutes", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, s := startedLongAgoBuildRig(t, row.edit, row.broken, row.admitted)
			r.ageSend(t, s, 1, "9 hours 31 minutes")
			r.step(t)
			if row.lost {
				wantRanAgain(t, r, mergebot.BuildServiceWork, mergebot.PushRunsAgain)
			} else {
				wantWaiting(t, r, "9 hours 31 minutes after the send")
			}
		})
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
