package mergebot_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

type bindingBeforeTheNextPush struct {
	mergebot.StagingStore
	run          int64
	tried, bound bool
}

func (s *bindingBeforeTheNextPush) IntendPush(ctx context.Context, repo string, id uuid.UUID, after int, run int64, push mergebot.StagingPush) (bool, error) {
	if after > 0 && !s.tried {
		s.tried = true
		bound, err := s.StagingStore.RecordStagingRun(ctx, repo, id, after, s.run)
		if err != nil {
			return false, err
		}
		s.bound = bound
	}
	return s.StagingStore.IntendPush(ctx, repo, id, after, run, push)
}

// A run that appears after the bot stored a push's lost work is not bound to that push: the
// recovery sends the next push against the push it stored the work for, which has no run.
func TestMergeBotStagingBindsNoRunToAPushWhoseLostWorkIsStored(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.g.noRuns = true
	r.step(t)
	if _, err := r.p.Exec(t.Context(), `update merge_bot_staging_pushes set sent_at=now()-interval '11 minutes'`); err != nil {
		t.Fatal(err)
	}
	other := &bindingBeforeTheNextPush{StagingStore: r.s, run: 100}
	r.b.Stagings = other
	r.step(t)
	s := r.first(t)
	if !other.tried || other.bound || s.Verdict != "" || len(s.Pushes) != 2 || s.Pushes[0].Run != 0 || s.Pushes[1].Reason != mergebot.PushOutsideCancel || s.Cancels["start"] != 1 || len(s.Cancels) != 1 {
		t.Fatalf("a run was bound to a push whose lost work was stored: tried=%t bound=%t %+v", other.tried, other.bound, s)
	}
}

// A stored cause of a push's run does not make that push's later lost run a run of failed tests
// again: here the bot stored the run's cause and stopped before its verdict, then checks that it
// could not read until both waits after the run's completion ended stored that lost work, and the
// bot stopped again. The next push is an outside cancel's.
func TestMergeBotStagingResumesAnOutsideCancelAfterAStoredCause(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.d.ended = map[int64]string{100: "failure"}
	r.g.jobs[100] = redStagingJobs()
	r.g.jobs[200] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, Status: "in_progress"}}
	verdict := &stagingStop{at: "after_verdict"}
	r.b.Stagings = &stoppingStagingStore{StagingStore: r.s, stop: verdict}
	r.step(t)
	if s := r.first(t); !verdict.hit || s.Verdict != "" || len(s.Pushes) != 1 || s.Pushes[0].CompletedAt.IsZero() || runCauses(t, r) != 1 {
		t.Fatalf("the bot did not stop after it stored the run's cause: hit=%t causes=%d %+v", verdict.hit, runCauses(t, r), s)
	}
	r.b.StagingGitHub = checksRefused{StagingReads: r.g}
	if _, err := r.p.Exec(t.Context(), `update merge_bot_staging_pushes set completed_at=now()-interval '21 minutes'`); err != nil {
		t.Fatal(err)
	}
	const unread = "the listed checks could not be read"
	cancels := &stagingStop{at: "after_observe_cancels"}
	r.b.Stagings = &stoppingStagingStore{StagingStore: r.s, stop: cancels}
	r.step(t)
	if s := r.first(t); !cancels.hit || len(s.Pushes) != 1 || s.Cancels[unread] != 1 || len(s.Cancels) != 1 {
		t.Fatalf("the bot did not stop after it stored the lost run: hit=%t %+v", cancels.hit, s)
	}
	r.step(t)
	if s := r.first(t); s.Verdict != "" || len(s.Pushes) != 2 || s.Pushes[1].Reason != mergebot.PushOutsideCancel || s.Cancels[unread] != 1 || len(s.Cancels) != 1 {
		t.Fatalf("the stored lost run was resumed as another reason's push: %+v", s)
	}
}

type failedTargetsRefusedOnce struct {
	mergebot.StagingReads
	refused bool
}

func (g *failedTargetsRefusedOnce) FailedTargets(ctx context.Context, repo string, run mergebot.GroupRun) (mergebot.RunFailures, error) {
	if !g.refused {
		g.refused = true
		return mergebot.RunFailures{}, errors.New("failed-target evidence unavailable")
	}
	return g.StagingReads.FailedTargets(ctx, repo, run)
}

type jobsRefusedOnRead struct {
	mergebot.StagingReads
	refuse, reads int
}

func (g *jobsRefusedOnRead) RunJobs(ctx context.Context, repo string, run int64) ([]mergebot.RunJob, error) {
	g.reads++
	if g.reads == g.refuse {
		return nil, errors.New("job list unavailable")
	}
	return g.StagingReads.RunJobs(ctx, repo, run)
}

func timedOutPushJobs() []mergebot.RunJob {
	return []mergebot.RunJob{
		{Name: mergebot.CIOKCheck, Status: "completed", Conclusion: "failure", Steps: 1, FailedSteps: 1},
		{Name: "slow test", Status: "completed", Conclusion: "timed_out"},
		{Name: "cancelled sibling", Status: "completed", Conclusion: "cancelled"},
	}
}

// A confirmed timeout stored with a cancelled run's end is a result: a later step whose jobs read
// fails waits for the next read, and tests the commit no second time.
func TestStagingPushRunKeepsATimeoutWhenALaterJobsReadFails(t *testing.T) {
	t.Parallel()
	r, d := pushStagingRig(t)
	d.completed, d.conclusion = true, "cancelled"
	r.g.jobs[100] = timedOutPushJobs()
	jobs := &jobsRefusedOnRead{StagingReads: r.g, refuse: 2}
	r.b.StagingGitHub = &timeoutReadOnce{StagingReads: jobs}
	r.step(t)
	if s := r.first(t); jobs.reads != 2 || s.Verdict != "" || len(s.Pushes) != 1 || s.Pushes[0].CompletedAt.IsZero() || len(s.Pushes[0].TimedOut) != 1 || len(s.Cancels) != 0 {
		t.Fatalf("a failed jobs read after the stored timeout did not wait: reads=%d %+v", jobs.reads, s)
	}
	r.step(t)
	requirePushRunUnknownSplit(t, r)
}

type cancelsCounted struct {
	mergebot.StagingStore
	calls int
}

func (s *cancelsCounted) ObserveCancels(ctx context.Context, repo string, id uuid.UUID, n int, run int64, works []string, named []int, reason string) (map[string]int, bool, error) {
	s.calls++
	return s.StagingStore.ObserveCancels(ctx, repo, id, n, run, works, named, reason)
}

// A confirmed timeout stored with a cancelled run's end is a result: a listing that no longer shows
// the run past the start grace does not restart the staging, and the bot tries to store no lost run.
func TestStagingPushRunKeepsATimeoutWhenTheListingLosesTheRun(t *testing.T) {
	t.Parallel()
	r, d := pushStagingRig(t)
	d.completed, d.conclusion = true, "cancelled"
	r.g.jobs[100] = timedOutPushJobs()
	storeATimeoutAndDefer(t, r)
	r.g.noRuns = true
	if _, err := r.p.Exec(t.Context(), `update merge_bot_staging_pushes set sent_at=now()-interval '11 minutes'`); err != nil {
		t.Fatal(err)
	}
	counted := &cancelsCounted{StagingStore: r.s}
	r.b.Stagings = counted
	r.step(t)
	if s := r.first(t); counted.calls != 0 || s.Verdict != "" || len(s.Pushes) != 1 || len(s.Cancels) != 0 {
		t.Fatalf("a listing without the run restarted a staging with a stored timeout: lost-work stores=%d %+v", counted.calls, s)
	}
	r.g.noRuns = false
	r.step(t)
	requirePushRunUnknownSplit(t, r)
}

type timeoutStoredFirst struct {
	mergebot.StagingStore
	stored bool
}

func (s *timeoutStoredFirst) ObserveCancels(ctx context.Context, repo string, id uuid.UUID, n int, run int64, works []string, named []int, reason string) (map[string]int, bool, error) {
	if !s.stored {
		s.stored = true
		if ok, err := s.StagingStore.RecordStagingTimeout(ctx, repo, id, n, run, []string{"slow test"}); err != nil || !ok {
			return nil, false, fmt.Errorf("the other pod's timeout was not stored: %t, %v", ok, err)
		}
	}
	return s.StagingStore.ObserveCancels(ctx, repo, id, n, run, works, named, reason)
}

// A confirmed timeout that another pod stored is a result for a pod that read the push before that
// store: here the bot's own jobs read fails, so it would test the cancelled run's commit again, and
// the store refuses that lost run. The next step reads the stored timeout and splits the group.
func TestStagingPushRunKeepsATimeoutAnotherPodStored(t *testing.T) {
	t.Parallel()
	r, d := pushStagingRig(t)
	d.completed, d.conclusion = true, "cancelled"
	r.g.jobs[100] = timedOutPushJobs()
	jobs := &jobsRefusedOnRead{StagingReads: r.g, refuse: 1}
	r.b.StagingGitHub = &timeoutReadOnce{StagingReads: jobs}
	other := &timeoutStoredFirst{StagingStore: r.s}
	r.b.Stagings = other
	r.step(t)
	if s := r.first(t); !other.stored || len(s.Pushes) != 1 || len(s.Pushes[0].TimedOut) != 1 || len(s.Cancels) != 0 {
		t.Fatalf("the bot stored a lost run after another pod stored the run's timeout: stored=%t %+v", other.stored, s)
	}
	r.step(t)
	requirePushRunUnknownSplit(t, r)
}

// storeATimeoutAndDefer runs a step that stores the cancelled run's confirmed timeout and defers
// the verdict, as the run's failure evidence is unreadable at that step.
func storeATimeoutAndDefer(t *testing.T, r *stagingRig) {
	t.Helper()
	evidence := &failedTargetsRefusedOnce{StagingReads: r.g}
	r.b.StagingGitHub = &timeoutReadOnce{StagingReads: evidence}
	r.step(t)
	if s := r.first(t); !evidence.refused || s.Verdict != "" || len(s.Pushes) != 1 || len(s.Pushes[0].TimedOut) != 1 || len(s.Cancels) != 0 {
		t.Fatalf("the verdict was not deferred after the timeout was stored: refused=%t %+v", evidence.refused, s)
	}
}

// lostWorkStoredFirst stores the push's lost work, as another pod whose listing lost the run, just
// before the bot's first end of the staging from the run.
type lostWorkStoredFirst struct {
	mergebot.StagingStore
	stored bool
}

func (s *lostWorkStoredFirst) storeFirst(ctx context.Context, repo string, id uuid.UUID, n int, run int64) error {
	if s.stored {
		return nil
	}
	s.stored = true
	if _, ok, err := s.StagingStore.ObserveCancels(ctx, repo, id, n, run, []string{"start"}, nil, mergebot.PushOutsideCancel); err != nil || !ok {
		return fmt.Errorf("the other pod's lost work was not stored: %t, %v", ok, err)
	}
	return nil
}

func (s *lostWorkStoredFirst) EndStaging(ctx context.Context, repo string, id uuid.UUID, expectPush int, expectRun int64, verdict mergebot.StagingVerdict, left []mergebot.StagingLeft, halves [][]int, mode string) (bool, error) {
	if err := s.storeFirst(ctx, repo, id, expectPush, expectRun); err != nil {
		return false, err
	}
	return s.StagingStore.EndStaging(ctx, repo, id, expectPush, expectRun, verdict, left, halves, mode)
}

func (s *lostWorkStoredFirst) EndUnknownStaging(ctx context.Context, repo string, id uuid.UUID, expectPush int, expectRun int64, reason string, namesOnlyMembers bool, mode string, issues map[int]string) (bool, error) {
	if err := s.storeFirst(ctx, repo, id, expectPush, expectRun); err != nil {
		return false, err
	}
	return s.StagingStore.EndUnknownStaging(ctx, repo, id, expectPush, expectRun, reason, namesOnlyMembers, mode, issues)
}

// requireAStaleVerdictWaits checks that the bot's end from a run read before another pod stored
// the push's lost work did not end the staging, and that the next step sent the stored recovery's
// push.
func requireAStaleVerdictWaits(t *testing.T, r *stagingRig, other *lostWorkStoredFirst) {
	t.Helper()
	r.step(t)
	if s := r.first(t); !other.stored || s.Verdict != "" || !reflect.DeepEqual(s.Cancels, map[string]int{"start": 1}) || len(recoveryLeft(t, r)) != 0 {
		t.Fatalf("a verdict read before the stored lost work ended the staging: stored=%t verdict %q, cancels %v, departures %+v; %s", other.stored, s.Verdict, s.Cancels, recoveryLeft(t, r), r.logs.String())
	}
	r.step(t)
	if s := r.first(t); s.Verdict != "" || len(s.Pushes) != 2 || s.Pushes[1].Reason != mergebot.PushOutsideCancel || len(recoveryLeft(t, r)) != 0 {
		t.Fatalf("the stored recovery did not send the next push: verdict %q, pushes %+v; %s", s.Verdict, s.Pushes, r.logs.String())
	}
}

// A verdict from a run that the bot read before another pod stored the push's lost work does not
// end the staging: here the run's failed test names member 2, and the other pod's listing lost the
// run. No member leaves, and the bot goes on with the stored recovery.
func TestMergeBotStagingAStaleVerdictWaitsForAStoredRecovery(t *testing.T) {
	t.Parallel()
	r, d := pushStagingRig(t)
	d.ended = map[int64]string{100: "failure"}
	r.g.jobs[100] = pushRedJobs()
	r.g.failures[100] = mergebot.RunFailures{Jobs: failureEntries(stagingFile(t, "staging-failed-targets.json"))}
	r.g.jobs[200] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, Status: "in_progress"}}
	other := &lostWorkStoredFirst{StagingStore: r.s}
	r.b.Stagings = other
	requireAStaleVerdictWaits(t, r, other)
}

// The same holds for a unit's red run that names no culprit: the unit is not held at its base, and
// the bot goes on with the stored recovery.
func TestMergeBotStagingAStaleUnknownVerdictWaitsForAStoredRecovery(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.group.Members = r.group.Members[:1]
	r.recordGroup(t)
	r.g.everyRun(redStagingJobs())
	r.g.jobs[200] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, Status: "in_progress"}}
	other := &lostWorkStoredFirst{StagingStore: r.s}
	r.b.Stagings = other
	requireAStaleVerdictWaits(t, r, other)
}

// earlierBuildLostWork is the insert with which a pod of the release before this one stores a
// push's lost work.
const earlierBuildLostWork = `insert into merge_bot_staging_cancels(repo,staging,n,run,work) select $1,$2,$3,$4,work from unnest($5::text[]) work on conflict do nothing`

// A pod of the release before this one stores lost work with its own insert, which takes no
// reason and no names, so it can store a work beside the recovery a pod of this release stored for
// the same push. The bot resumes that recovery from both rows, as the staging read gives them, and
// sends the next push.
func TestMergeBotStagingResumesARecoveryBesideAnEarlierBuildsLostWork(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.g.jobs[100] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, Status: "in_progress"}}
	r.g.jobs[200] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, Status: "in_progress"}}
	r.step(t)
	s := r.first(t)
	if len(s.Pushes) != 1 || s.Pushes[0].Run != 100 {
		t.Fatalf("the first push's run was not bound: %+v", s)
	}
	if _, ok, err := r.s.ObserveCancels(t.Context(), stagingRepo, s.ID, 1, 100, []string{"workflow (cancelled)"}, []int{}, mergebot.PushOutsideCancel); err != nil || !ok {
		t.Fatalf("this release's recovery = %t, %v", ok, err)
	}
	if _, err := r.p.Exec(t.Context(), earlierBuildLostWork, stagingRepo, s.ID, 1, 100, []string{"start"}); err != nil {
		t.Fatal(err)
	}
	r.step(t)
	if s := r.first(t); s.Verdict != "" || len(s.Pushes) != 2 || s.Pushes[1].Reason != mergebot.PushOutsideCancel || !reflect.DeepEqual(s.Cancels, map[string]int{"start": 1, "workflow (cancelled)": 1}) {
		t.Fatalf("the recovery beside an earlier build's lost work was not resumed: verdict %q, cancels %v, pushes %+v; %s", s.Verdict, s.Cancels, s.Pushes, r.logs.String())
	}
}

// A pod of the release before this one reads no stored timeout before its insert, so it can store
// lost work for a push whose timeout a pod of this release stored, and then stop before its next
// push. The bot goes on with that lost work and sends the next push.
func TestMergeBotStagingGoesOnWhereAnEarlierBuildStoresLostWorkBesideATimeout(t *testing.T) {
	t.Parallel()
	r, d := pushStagingRig(t)
	d.ended = map[int64]string{100: "cancelled"}
	r.g.jobs[100] = timedOutPushJobs()
	r.g.jobs[200] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, Status: "in_progress"}}
	storeATimeoutAndDefer(t, r)
	if _, err := r.p.Exec(t.Context(), earlierBuildLostWork, stagingRepo, r.first(t).ID, 1, 100, []string{"start"}); err != nil {
		t.Fatal(err)
	}
	r.step(t)
	if s := r.first(t); s.Verdict != "" || len(s.Pushes) != 2 || s.Pushes[1].Reason != mergebot.PushOutsideCancel {
		t.Fatalf("the bot did not go on with an earlier build's lost work beside a timeout: verdict %q, pushes %+v; %s", s.Verdict, s.Pushes, r.logs.String())
	}
}

// The lost work that a pod of the release before stored beside a stored timeout counts as a run
// with no result: the bot steps on from it to a next push, and the third lost run ends the staging
// cancelled three times, with a departure of each member.
func TestMergeBotStagingEndsThriceCancelledFromAnEarlierBuildsLostWorkBesideATimeout(t *testing.T) {
	t.Parallel()
	r, d := pushStagingRig(t)
	d.completed, d.conclusion = true, "cancelled"
	r.g.jobs[100] = timedOutPushJobs()
	r.g.jobs[200] = pushJobs("cancelled")
	r.g.jobs[300] = pushJobs("cancelled")
	storeATimeoutAndDefer(t, r)
	if _, err := r.p.Exec(t.Context(), earlierBuildLostWork, stagingRepo, r.first(t).ID, 1, 100, []string{"start"}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4 && r.first(t).Verdict == ""; i++ {
		r.step(t)
	}
	s := r.first(t)
	left := recoveryLeft(t, r)
	if s.Verdict != mergebot.StagingCancelledThrice || len(s.Pushes) != 3 || s.Pushes[1].Reason != mergebot.PushOutsideCancel || len(left) != len(s.Members) {
		t.Fatalf("the third lost run did not end the staging cancelled three times: verdict %q, pushes %+v, departures %+v; %s", s.Verdict, s.Pushes, left, r.logs.String())
	}
	for _, row := range left {
		if row.Reason != mergebot.LeftCancelledThrice {
			t.Fatalf("departure %+v, want cancelled three times", row)
		}
	}
}

// A confirmed timeout stored with a cancelled run's end is a result, whatever a later jobs list
// shows beside a cancelled sibling: the timed-out job missing, an ordinary job or private-names, a
// passing job under its name, or no verdict job. The checks at the staging commit stay those the
// bot judged when it stored the timeout: a later jobs list does not remove a check run. The group
// splits, and is not run again.
func TestStagingPushRunKeepsATimeoutWhenALaterListLosesTheJob(t *testing.T) {
	t.Parallel()
	ciOK := mergebot.RunJob{Name: mergebot.CIOKCheck, Status: "completed", Conclusion: "failure", Steps: 1, FailedSteps: 1}
	sibling := mergebot.RunJob{Name: "cancelled sibling", Status: "completed", Conclusion: "cancelled"}
	for _, tc := range []struct {
		name, timedOut string
		later          []mergebot.RunJob
	}{
		{"omitted", "slow test", []mergebot.RunJob{ciOK, sibling}},
		{"private_names", "private-names", []mergebot.RunJob{ciOK, sibling}},
		{"passing_namesake", "slow test", []mergebot.RunJob{ciOK, {Name: "slow test", Status: "completed", Conclusion: "success"}, sibling}},
		{"no_verdict_job", "slow test", []mergebot.RunJob{sibling}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, d := pushStagingRig(t)
			d.completed, d.conclusion = true, "cancelled"
			r.g.jobs[100] = []mergebot.RunJob{ciOK, {Name: tc.timedOut, Status: "completed", Conclusion: "timed_out"}, sibling}
			storeATimeoutAndDefer(t, r)
			checks, statuses := r.g.jobsAsChecks(t.Context(), "sha")
			r.atStagingCommit(checks, statuses...)
			r.g.jobs[100] = tc.later
			r.step(t)
			requirePushRunUnknownSplit(t, r)
		})
	}
}

// A stored timeout is an unknown part of the run where a later jobs read shows the job only
// cancelled, and under #17621 (finding 12) it proves no member and blames none: a member that a
// complete failed-test file proves leaves beside it, and the others run again together. Here the
// file names member 2.
func TestStagingPushRunAStoredTimeoutLetsAProvenMemberLeave(t *testing.T) {
	t.Parallel()
	r, d := pushStagingRig(t)
	d.completed, d.conclusion = true, "cancelled"
	r.g.jobs[100] = timedOutPushJobs()
	r.g.failures[100] = mergebot.RunFailures{Jobs: failureEntries(stagingFile(t, "staging-failed-targets.json"))}
	storeATimeoutAndDefer(t, r)
	r.step(t)
	s := r.first(t)
	var verdict string
	err := r.p.QueryRow(t.Context(), `select verdict from merge_bot_run_causes where repo=$1 and run=100 and attempt=1`, stagingRepo).Scan(&verdict)
	left := recoveryLeft(t, r)
	if s.Verdict != mergebot.StagingLeaves || len(s.Pushes) != 1 || len(s.Cancels) != 0 || err != nil || verdict != "leaves" ||
		len(left) != 1 || left[0].Number != 2 || left[0].Reason != mergebot.LeftOwnFailure {
		t.Fatalf("a stored timeout beside a file that proves #2: run cause %q, %v; departures %+v; %+v; want #2 alone to leave; %s", verdict, err, left, s, r.logs.String())
	}
}

// A run's end that a pod of an earlier build stored without the run's timeout does not hide the
// timeout: the next read that confirms the timeout stores it beside that end, and the group splits.
func TestStagingPushRunStoresATimeoutAfterAnEarlierEnd(t *testing.T) {
	t.Parallel()
	r, d := pushStagingRig(t)
	r.g.jobs[100] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, Status: "in_progress"}}
	r.step(t)
	if s := r.first(t); len(s.Pushes) != 1 || s.Pushes[0].Run != 100 || !s.Pushes[0].CompletedAt.IsZero() {
		t.Fatalf("the push's run was not bound in flight: %+v", s)
	}
	if _, err := r.p.Exec(t.Context(), `update merge_bot_staging_pushes set completed_at=now()`); err != nil {
		t.Fatal(err)
	}
	d.completed, d.conclusion = true, "cancelled"
	r.g.jobs[100] = timedOutPushJobs()
	storeATimeoutAndDefer(t, r)
	r.step(t)
	requirePushRunUnknownSplit(t, r)
}

type recoveryStoredFirst struct {
	mergebot.StagingStore
	works  []string
	reason string
	stored bool
}

func (s *recoveryStoredFirst) ObserveCancels(ctx context.Context, repo string, id uuid.UUID, n int, run int64, works []string, named []int, reason string) (map[string]int, bool, error) {
	if !s.stored {
		s.stored = true
		if _, ok, err := s.StagingStore.ObserveCancels(ctx, repo, id, n, run, s.works, nil, s.reason); err != nil || !ok {
			return nil, false, fmt.Errorf("the other pod's recovery was not stored: %t, %v", ok, err)
		}
	}
	return s.StagingStore.ObserveCancels(ctx, repo, id, n, run, works, named, reason)
}

// One push has one recovery: here another pod stored its run's failed tests to run again and
// stopped, and the bot, which read the push before that store, sees a listing without the run
// past the grace. The bot goes on with the stored recovery and stores no lost run.
func TestMergeBotStagingKeepsAPushsFirstRecovery(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.g.jobs[100] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, Status: "in_progress"}}
	r.g.jobs[200] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, Status: "in_progress"}}
	r.step(t)
	if s := r.first(t); len(s.Pushes) != 1 || s.Pushes[0].Run != 100 {
		t.Fatalf("the first push's run was not bound: %+v", s)
	}
	r.g.noRuns = true
	if _, err := r.p.Exec(t.Context(), `update merge_bot_staging_pushes set sent_at=now()-interval '11 minutes'`); err != nil {
		t.Fatal(err)
	}
	other := &recoveryStoredFirst{StagingStore: r.s, works: []string{"test-arm64 (1)"}, reason: mergebot.PushRunsAgain}
	r.b.Stagings = other
	r.step(t)
	if s := r.first(t); !other.stored || s.Verdict != "" || len(s.Pushes) != 2 || s.Pushes[1].Reason != mergebot.PushRunsAgain || !reflect.DeepEqual(s.Cancels, map[string]int{"test-arm64 (1)": 1}) {
		t.Fatalf("the bot stored a second recovery of one push: stored=%t %+v", other.stored, s)
	}
}

// A third lost run that names no pull request keeps naming none when the bot stops after it
// stored the run and before the end, and the next step ends the staging from the stored run. Each
// run was cancelled before any job ran.
func TestMergeBotStagingResumesAThirdLostRunThatNamesNoPullRequest(t *testing.T) {
	t.Parallel()
	r, d := pushStagingRig(t)
	d.completed, d.conclusion = true, "cancelled"
	r.g.everyRun([]mergebot.RunJob{})
	end := &stagingStop{at: "after_verdict"}
	r.b.Stagings = &stoppingStagingStore{StagingStore: r.s, stop: end}
	for range 3 {
		if r.step(t); end.hit {
			break
		}
	}
	if s := r.first(t); !end.hit || s.Verdict != "" || len(s.Pushes) != 3 || !reflect.DeepEqual(s.Pushes[2].Cancelled, []string{"workflow (cancelled)"}) || s.Pushes[2].CancelNamed == nil {
		t.Fatalf("the bot did not stop after it stored the third lost run: hit=%t %+v", end.hit, s)
	}
	r.step(t)
	if s := r.first(t); s.Verdict != mergebot.StagingCancelledThrice || len(s.Pushes) != 3 || s.Cancels["workflow (cancelled)"] != 3 {
		t.Fatalf("the stored third lost run did not end the staging: %+v", s)
	}
	requireDeparturesName(t, r, map[int][]int{1: {}, 2: {}, 3: {}, 4: {}})
}
