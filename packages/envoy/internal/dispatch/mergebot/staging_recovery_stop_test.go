package mergebot_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// bindingBeforeTheNextPush is a second pod that read the newest push before the bot stored its
// lost work: as the bot intends the next push, that pod binds run, which GitHub now lists, to the
// push it read.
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
// again: here the bot stored the run's cause and stopped before its verdict, then a listing that
// omits the run past the grace stored the work "start" and the bot stopped again. The next push
// is an outside cancel's.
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
	r.g.noRuns = true
	if _, err := r.p.Exec(t.Context(), `update merge_bot_staging_pushes set sent_at=now()-interval '11 minutes'`); err != nil {
		t.Fatal(err)
	}
	cancels := &stagingStop{at: "after_observe_cancels"}
	r.b.Stagings = &stoppingStagingStore{StagingStore: r.s, stop: cancels}
	r.step(t)
	if s := r.first(t); !cancels.hit || len(s.Pushes) != 1 || s.Cancels["start"] != 1 || len(s.Cancels) != 1 {
		t.Fatalf("the bot did not stop after it stored the lost run: hit=%t %+v", cancels.hit, s)
	}
	r.step(t)
	if s := r.first(t); s.Verdict != "" || len(s.Pushes) != 2 || s.Pushes[1].Reason != mergebot.PushOutsideCancel || s.Cancels["start"] != 1 || len(s.Cancels) != 1 {
		t.Fatalf("the stored lost run was resumed as another reason's push: %+v", s)
	}
}

// failedTargetsRefusedOnce is GitHub refusing a run's failure evidence at the first read alone.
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

// A confirmed timeout in a cancelled run stays failed test work when the step that confirmed it
// stops before the verdict: here the failure evidence is unreadable at that step, and every later
// jobs read cannot read the job's annotations, so it shows the job cancelled.
func TestStagingPushRunKeepsATimeoutAcrossADeferredVerdict(t *testing.T) {
	t.Parallel()
	r, d := pushStagingRig(t)
	d.completed, d.conclusion = true, "cancelled"
	r.g.jobs[100] = []mergebot.RunJob{
		{Name: mergebot.CIOKCheck, Status: "completed", Conclusion: "failure", Steps: 1, FailedSteps: 1},
		{Name: "slow test", Status: "completed", Conclusion: "timed_out"},
		{Name: "cancelled sibling", Status: "completed", Conclusion: "cancelled"},
	}
	evidence := &failedTargetsRefusedOnce{StagingReads: r.g}
	r.b.StagingGitHub = &timeoutReadOnce{StagingReads: evidence}
	r.step(t)
	if s := r.first(t); !evidence.refused || s.Verdict != "" || len(s.Pushes) != 1 || s.Pushes[0].CompletedAt.IsZero() {
		t.Fatalf("the verdict was not deferred after the run's end was stored: refused=%t %+v", evidence.refused, s)
	}
	r.step(t)
	requirePushRunUnknownSplit(t, r)
}
