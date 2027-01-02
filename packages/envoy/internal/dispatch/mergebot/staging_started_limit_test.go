package mergebot_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

const unendedRunWork = "workflow (no result within its limit)"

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

func (r *stagingRig) ageSend(t *testing.T, s mergebot.Staging, n int, age string) {
	t.Helper()
	if _, err := r.p.Exec(t.Context(), `update merge_bot_staging_pushes set sent_at=now()-$3::interval,
		build_read_at=case when build_read_at is not null then now()-$3::interval end where staging=$1 and n=$2`, s.ID, n, age); err != nil {
		t.Fatal(err)
	}
}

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

func wantWaiting(t *testing.T, r *stagingRig, when string) {
	t.Helper()
	if got := r.first(t); got.Verdict != "" || !got.EndedAt.IsZero() || len(got.Pushes) != 1 || len(got.Pushes[0].Cancelled) != 0 || len(got.Cancels) != 0 {
		t.Fatalf("%s the staging did not wait on its started test: %+v; logs %s", when, got, r.logs.String())
	}
}

func wantRanAgain(t *testing.T, r *stagingRig, work, reason string) {
	t.Helper()
	got := r.first(t)
	if got.Verdict != "" || !got.EndedAt.IsZero() || len(got.Pushes) != 2 || !slices.Equal(got.Pushes[0].Cancelled, []string{work}) ||
		got.Pushes[1].Reason != reason || got.Pushes[1].SentAt.IsZero() {
		t.Fatalf("the started test did not end as lost with its push run again (lost work %q, reason %q): %+v; logs %s", work, reason, got, r.logs.String())
	}
}

type countedChanges struct {
	mergebot.StagingReads
	reads   atomic.Int64
	planted bool
}

func (c *countedChanges) Changes(ctx context.Context, repo string, number int, head string) (mergebot.MemberChange, error) {
	if c.planted {
		c.reads.Add(1)
		if _, err := c.StagingReads.Changes(ctx, repo, number, head); err != nil {
			return mergebot.MemberChange{}, err
		}
	}
	c.reads.Add(1)
	return c.StagingReads.Changes(ctx, repo, number, head)
}

func lossRequestsOver(reads, grants int64, members, lost int) string {
	if reads > int64(members*lost) || grants > int64(lost) {
		return fmt.Sprintf("%d change reads and %d grants, over %d and %d for %d lost runs of %d members", reads, grants, members*lost, lost, lost, members)
	}
	return ""
}

func buildEventsOf(t *testing.T, r *stagingRig, s mergebot.Staging, n int) []mergebot.BuildEvent {
	t.Helper()
	events, err := r.s.BuildEvents(t.Context(), stagingRepo, s.ID, n)
	if err != nil {
		t.Fatal(err)
	}
	return events
}

func sentBuildRig(t *testing.T) (*stagingRig, *mergebot.BuildTester, func(mergebot.Staging, *mergebot.FailedTargetsFile), mergebot.Staging) {
	t.Helper()
	return sentBuildRigWith(t, nil)
}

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

func startedLongAgoBuildRig(t *testing.T, edit func(*mergebot.BuildTester), broken func(*testing.T, *mergebot.BuildTester) *mergebot.BuildTester, admittedAgo string) (*stagingRig, mergebot.Staging) {
	t.Helper()
	r, tester, _, s := sentBuildRigWith(t, edit)
	r.b.BuildTester = broken(t, tester)
	admitPlanAgo(t, r, s, admittedAgo)
	return r, s
}

func admitPlanAgo(t *testing.T, r *stagingRig, s mergebot.Staging, admittedAgo string) {
	t.Helper()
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
}

func noBuildTester(*testing.T, *mergebot.BuildTester) *mergebot.BuildTester { return nil }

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

// A pass whose read of the bound run fails, and whose read of the failed targets of a job that
// failed in setup then fails too, still found the run unreadable: 6 hours 31 minutes after the
// send, with no good read since, the run ends as lost and its push runs again.
func TestStagingStartedGitHubRunWhoseRunAndFailureReadsFailRunsAgainAtItsLimit(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.g.jobs[100] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, Status: "in_progress"}}
	r.step(t)
	s := r.first(t)
	if len(s.Pushes) != 1 || s.Pushes[0].Run != 100 || !s.Pushes[0].CompletedAt.IsZero() {
		t.Fatalf("the push did not bind its running run: %+v", s)
	}
	r.g.jobs[100] = append(r.g.jobs[100], mergebot.RunJob{CheckRunID: 501, Name: "setup shard", HeadSHA: "sha", Status: "completed",
		Conclusion: "failure", Steps: 2, FailedSteps: 1, FailedInSetupStep: true})
	reads := &failingRunReads{StagingReads: r.g, failing: true, reads: map[int64]int{}}
	r.b.StagingGitHub = unreadablePushRunFailures{reads}
	r.ageSend(t, s, 1, "6 hours 29 minutes")
	r.step(t)
	wantWaiting(t, r, "6 hours 29 minutes after the send")
	if logs := r.logs.String(); reads.readsOf(100) == 0 || !strings.Contains(logs, "failed-target evidence unavailable") {
		t.Fatalf("UNKNOWN: the pass did not fail both its run read and its failed-target read, so the row tests nothing; logs %s", logs)
	}
	r.ageSend(t, s, 1, "6 hours 31 minutes")
	r.step(t)
	wantRanAgain(t, r, unendedRunWork, mergebot.PushOutsideCancel)
}

// A GitHub staging run whose reads fail on this bot, but which another bot read well a minute ago,
// is not lost 6 hours 31 minutes after its send: as for a build, its limit is also 30 minutes after
// the last good read of any bot, which each pass whose read of the bound run gives no error stamps
// (StagingPush.BuildReadAt). Once that read is 31 minutes old, the run ends.
func TestStagingStartedGitHubRunThatAnotherBotReadsIsNotLostAtItsLimit(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.g.jobs[100] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, Status: "in_progress"}}
	r.step(t)
	s := r.first(t)
	if len(s.Pushes) != 1 || s.Pushes[0].Run != 100 || s.Pushes[0].BuildReadAt.IsZero() {
		t.Fatalf("the good read of the bound run left no stamp: %+v", s)
	}
	r.b.StagingGitHub = &failingRunReads{StagingReads: r.g, failing: true, reads: map[int64]int{}}
	counted := &countedStagingWrites{StagingStore: r.s}
	r.b.Stagings = counted
	r.ageSendAndRead(t, s, 1, "6 hours 31 minutes", "1 minute")
	r.step(t)
	wantWaiting(t, r, "6 hours 31 minutes after the send and a minute after another bot's good read,")
	r.ageSendAndRead(t, s, 1, "6 hours 31 minutes", "30 minutes 30 seconds")
	r.step(t)
	wantWaiting(t, r, "30 minutes 30 seconds after another bot's stamp, whose last good read can trail it by up to a minute,")
	if stamps, unended := counted.counts(); stamps != 0 || unended != 0 {
		t.Fatalf("a pass whose read failed stamped %d reads and tried %d losses; want neither, as the bot's own limit holds", stamps, unended)
	}
	r.ageSendAndRead(t, s, 1, "6 hours 31 minutes", "32 minutes")
	r.step(t)
	wantRanAgain(t, r, unendedRunWork, mergebot.PushOutsideCancel)
	if _, unended := counted.counts(); unended != 1 {
		t.Fatalf("UNKNOWN: the loss went through %d counted store calls; the counter did not see it", unended)
	}
}

// A GitHub staging run whose read fails on this bot, 6 hours 31 minutes after its send and 31
// minutes after the last good read, is not lost where another bot stamps a good read after this
// bot read the staging: the bot judges the limit passed and asks the store, and the store, which
// judges again under the staging's row, refuses the loss.
func TestStagingStartedGitHubRunWhoseReadAnotherBotStampsAfterTheReadIsNotLost(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.g.jobs[100] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, Status: "in_progress"}}
	r.step(t)
	s := r.first(t)
	if len(s.Pushes) != 1 || s.Pushes[0].Run != 100 || s.Pushes[0].BuildReadAt.IsZero() {
		t.Fatalf("the good read of the bound run left no stamp: %+v", s)
	}
	stamped := make(chan error, 1)
	r.b.StagingGitHub = &failingRunReads{StagingReads: r.g, failing: true, reads: map[int64]int{}, beforeFail: func(int64) {
		stamped <- r.s.RecordBuildRead(context.WithoutCancel(t.Context()), stagingRepo, s.ID, 1)
	}}
	counted := &countedStagingWrites{StagingStore: r.s}
	r.b.Stagings = counted
	r.ageSendAndRead(t, s, 1, "6 hours 31 minutes", "31 minutes")
	r.step(t)
	select {
	case err := <-stamped:
		if err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatalf("UNKNOWN: the bot read no run, so the other bot stamped nothing; logs %s", r.logs.String())
	}
	wantWaiting(t, r, "6 hours 31 minutes after the send, with another bot's stamp after the read,")
	if _, unended := counted.counts(); unended != 1 {
		t.Fatalf("the bot tried %d losses; want one, refused by the store", unended)
	}
}

// A bot stamps a good read of a bound GitHub run at most once a minute (BuildReadStampEvery), and
// never after the run's completion is stored: a later stamp would move the stalled end's progress.
func TestStagingStartedGitHubRunStampsAGoodReadOnceAMinuteUntilItCompletes(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.g.jobs[100] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, Status: "in_progress"}}
	r.step(t)
	s := r.first(t)
	if len(s.Pushes) != 1 || s.Pushes[0].Run != 100 || s.Pushes[0].BuildReadAt.IsZero() {
		t.Fatalf("the good read of the bound run left no stamp: %+v", s)
	}
	counted := &countedStagingWrites{StagingStore: r.s}
	r.b.Stagings = counted
	r.step(t)
	if stamps, _ := counted.counts(); stamps != 0 {
		t.Fatalf("a pass within a minute of the last stamp stamped %d times; want none", stamps)
	}
	r.ageSendAndRead(t, s, 1, "10 minutes", "2 minutes")
	r.step(t)
	if stamps, _ := counted.counts(); stamps != 1 {
		t.Fatalf("a pass 2 minutes after the last stamp stamped %d times; want one", stamps)
	}
	r.g.jobs[100] = greenStagingJobs()
	r.b.StagingGitHub = failingRunJobs{r.g}
	r.step(t)
	if got := r.first(t); len(got.Pushes) != 1 || got.Pushes[0].CompletedAt.IsZero() {
		t.Fatalf("UNKNOWN: the run's completion was not stored, so the stamp after it cannot be judged: %+v; logs %s", got, r.logs.String())
	}
	r.ageSendAndRead(t, s, 1, "10 minutes", "2 minutes")
	before, _ := counted.counts()
	r.step(t)
	if after, _ := counted.counts(); after != before {
		t.Fatalf("a pass after the run's completion was stored stamped %d times; want none", after-before)
	}
}

type failingRunJobs struct{ mergebot.StagingReads }

func (failingRunJobs) RunJobs(context.Context, string, int64) ([]mergebot.RunJob, error) {
	return nil, errors.New("GitHub gave no answer to the jobs read")
}

type failingLastGroup struct{ mergebot.BotStore }

func (failingLastGroup) LastGroup(context.Context, string) (mergebot.Group, bool, error) {
	return mergebot.Group{}, false, errors.New("the database gave no answer to the last group")
}

type failingStagingWrites struct {
	mergebot.StagingStore
	completion bool
}

func (failingStagingWrites) RecordBuildRead(context.Context, string, uuid.UUID, int) error {
	return errors.New("the database gave no answer to the read stamp")
}

func (f failingStagingWrites) RecordStagingCompletion(ctx context.Context, repo string, id uuid.UUID, n int, run int64) (bool, error) {
	if f.completion {
		return false, errors.New("the database gave no answer to the completion")
	}
	return f.StagingStore.RecordStagingCompletion(ctx, repo, id, n, run)
}

type countedStagingWrites struct {
	mergebot.StagingStore
	mu              sync.Mutex
	stamps, unended int
}

func (c *countedStagingWrites) RecordBuildRead(ctx context.Context, repo string, id uuid.UUID, n int) error {
	c.mu.Lock()
	c.stamps++
	c.mu.Unlock()
	return c.StagingStore.RecordBuildRead(ctx, repo, id, n)
}

func (c *countedStagingWrites) ObserveUnendedTest(ctx context.Context, repo string, id uuid.UUID, n int, run int64, work, reason string, build *mergebot.UnendedBuild) (bool, error) {
	c.mu.Lock()
	c.unended++
	c.mu.Unlock()
	return c.StagingStore.ObserveUnendedTest(ctx, repo, id, n, run, work, reason, build)
}

func (c *countedStagingWrites) counts() (stamps, unended int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.stamps, c.unended
}

// A GitHub staging run 6 hours 31 minutes after its send is lost only where the pass's own read of
// the run failed and no bot read it well for 30 minutes. A pass that read the run as in progress and
// then failed to read its jobs, a pass that failed before it read the run (the last group), and a
// pass that read the run complete and could not record the completion did not find the run
// unreadable, and lose nothing, also where the stamp of their good read fails, so no stamp holds the
// run; the next pass records that end and passes the staging.
func TestStagingStartedGitHubRunIsLostOnlyWhereItsOwnReadFails(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, failure string
		break_        func(*stagingRig)
		then          func(*testing.T, *stagingRig)
	}{
		{name: "read_in_progress_and_the_jobs_read_fails", failure: "GitHub gave no answer to the jobs read", break_: func(r *stagingRig) {
			r.b.StagingGitHub = failingRunJobs{r.g}
		}},
		{name: "the_last_group_read_fails", failure: "the database gave no answer to the last group", break_: func(r *stagingRig) { r.b.Store = failingLastGroup{r.s} }},
		{name: "read_complete_and_the_completion_record_fails", failure: "the database gave no answer to the completion", break_: func(r *stagingRig) {
			r.g.jobs[100] = greenStagingJobs()
			r.b.Stagings = failingStagingWrites{StagingStore: r.s, completion: true}
		}, then: func(t *testing.T, r *stagingRig) {
			r.b.Stagings = r.s
			r.step(t)
			if got := r.first(t); got.Verdict != mergebot.StagingPassed || len(got.Pushes) != 1 || got.Pushes[0].CompletedAt.IsZero() {
				t.Fatalf("the next pass did not record the run's end and pass the staging: %+v; logs %s", got, r.logs.String())
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newStagingRig(t)
			r.g.jobs[100] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, Status: "in_progress"}}
			r.step(t)
			s := r.first(t)
			if len(s.Pushes) != 1 || s.Pushes[0].Run != 100 || !s.Pushes[0].CompletedAt.IsZero() {
				t.Fatalf("the push did not bind its running run: %+v", s)
			}
			r.b.Stagings = failingStagingWrites{StagingStore: r.s}
			row.break_(r)
			r.ageSend(t, s, 1, "6 hours 31 minutes")
			r.step(t)
			if got := r.first(t); got.Verdict != "" || len(got.Pushes) != 1 || len(got.Pushes[0].Cancelled) != 0 {
				t.Fatalf("6 hours 31 minutes after the send the run was lost: %+v; logs %s", got, r.logs.String())
			}
			if !strings.Contains(r.logs.String(), row.failure) {
				t.Fatalf("UNKNOWN: the pass did not fail with %q, so the row tested nothing; logs %s", row.failure, r.logs.String())
			}
			if row.then != nil {
				row.then(t, r)
			}
		})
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
			r.ageSendAndRead(t, s, 1, "9 hours 31 minutes", "30 minutes 30 seconds")
			r.step(t)
			wantWaiting(t, r, "30 minutes 30 seconds after another bot's stamp, whose last good read can trail it by up to a minute,")
			r.ageSendAndRead(t, s, 1, "9 hours 31 minutes", "32 minutes")
			r.step(t)
			wantRanAgain(t, r, mergebot.BuildServiceWork, mergebot.PushRunsAgain)
		})
	}
}

// A build staging whose journal holds a result, and whose bot has no build tester to act on it, is
// not lost at its test limit while the result is new: a bot with a tester replays it at its next
// pass. A pass or a failure that the journal holds is kept, however old: the staging waits for a bot
// with a tester to act on it, and is never stored as lost. A result of none that no bot acted on for
// 30 minutes is lost at the limit, and the push runs again. The journal keeps the result as the
// push's, with no result of none after it.
func TestStagingStartedBuildWhoseResultTheJournalHoldsIsLostOnlyOnceNoBotActsOnIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, result, recorded string
		lost                   bool
	}{
		{"passed_a_minute_old", "passed", "1 minute", false},
		{"passed_31_minutes_old", "passed", "31 minutes", false},
		{"failed_31_minutes_old", "failed", "31 minutes", false},
		{"none_a_minute_old", "none", "1 minute", false},
		{"none_31_minutes_old", "none", "31 minutes", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, s := startedLongAgoBuildRig(t, nil, noBuildTester, "9 hours 30 minutes")
			r.appendAgedBuildEvent(t, mergebot.BuildEvent{Repo: stagingRepo, Staging: s.ID, Push: 1,
				Kind: mergebot.BuildResult, Result: row.result, TargetReportsDigest: strings.Repeat("a", 64)}, row.recorded)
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
			if !slices.Equal(results, []string{row.result}) {
				t.Fatalf("the journal's results of the push are %q, want the %s result alone", results, row.result)
			}
		})
	}
}

// A pass that the journal holds, and that no bot acted on for 31 minutes, 9 hours 31 minutes after
// the send, waits on a bot with no build tester, and the next bot with a tester acts on it: the
// staging passes on its one push. A tester with no worker reader acts on it too, as the pass needs
// no read of a worker.
func TestStagingStartedBuildPassTheJournalHoldsWaitsForABotWithATester(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		edit func(*mergebot.BuildTester)
	}{
		{"tester", nil},
		{"tester_with_no_worker_reader", func(tester *mergebot.BuildTester) { tester.Workers = nil }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, tester, _, s := sentBuildRig(t)
			r.b.BuildTester = nil
			admitPlanAgo(t, r, s, "9 hours 30 minutes")
			r.appendAgedBuildEvent(t, mergebot.BuildEvent{Repo: stagingRepo, Staging: s.ID, Push: 1,
				Kind: mergebot.BuildResult, Result: "passed", TargetReportsDigest: strings.Repeat("a", 64)}, "31 minutes")
			r.ageSend(t, s, 1, "9 hours 31 minutes")
			r.step(t)
			wantWaiting(t, r, "on a bot with no build tester, 9 hours 31 minutes after the send and 31 minutes after the pass,")
			r.b.BuildTester = mergebot.RestartBuildTesterWithForTest(t, tester, row.edit)
			r.step(t)
			if got := r.first(t); got.Verdict != mergebot.StagingPassed || len(got.Pushes) != 1 || len(got.Cancels) != 0 {
				t.Fatalf("the bot with a tester did not act on the pass the journal holds: %+v; logs %s", got, r.logs.String())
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

// A lost started build sends GitHub requests that main, where such a build never ends, does not
// send: the loss runs its push again in the same pass, and that push reads each member's change and
// asks for one staging grant, as every push does (membersAccess). The pass that waits, 9 hours 29
// minutes after the send, sends neither. The bound is one change read for each member and one grant
// for each lost run; at most CancelLimit-1 lost runs of a staging push again, as the third run with
// no result ends it. The control plants one more change read for each member, and the bound reports
// it.
func TestStagingStartedBuildLossSendsBoundedGitHubRequests(t *testing.T) {
	t.Parallel()
	if mergebot.CancelLimit-1 != 2 {
		t.Fatalf("CancelLimit is %d; the named limit counts 2 lost runs that push again", mergebot.CancelLimit)
	}
	for _, row := range []struct {
		name    string
		planted bool
	}{{"bound", false}, {"control_one_more_read_for_each_member", true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, s := startedLongAgoBuildRig(t, nil, managerGivesNoAnswer, "9 hours 30 minutes")
			changes := &countedChanges{StagingReads: r.b.StagingGitHub, planted: row.planted}
			r.b.StagingGitHub = changes
			var grants atomic.Int64
			r.tokens.onAccess = func() { grants.Add(1) }
			r.ageSend(t, s, 1, "9 hours 29 minutes")
			r.step(t)
			wantWaiting(t, r, "9 hours 29 minutes after the send")
			if waited := lossRequestsOver(changes.reads.Load(), grants.Load(), len(s.Members), 0); waited != "" {
				t.Fatalf("the pass that waits sent %s", waited)
			}
			r.ageSend(t, s, 1, "9 hours 31 minutes")
			r.step(t)
			wantRanAgain(t, r, mergebot.BuildServiceWork, mergebot.PushRunsAgain)
			if changes.reads.Load() == 0 || grants.Load() == 0 {
				t.Fatalf("UNKNOWN: the push after the loss sent %d change reads and %d grants; the counters saw no push", changes.reads.Load(), grants.Load())
			}
			over := lossRequestsOver(changes.reads.Load(), grants.Load(), len(s.Members), 1)
			if row.planted == (over == "") {
				t.Fatalf("the bound reports %q for %d members, with one more read planted %t", over, len(s.Members), row.planted)
			}
		})
	}
}
