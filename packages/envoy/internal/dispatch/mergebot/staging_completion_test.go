package mergebot_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// The completion the bot keeps is its selected run's, the lowest of the push's ref: another run's
// completion, or a listing that misses the run, starts no wait. The listed checks decide on their
// own (spec R21), so ci-ok runs at the commit until the selected run completes.
func TestStagingObservesItsSelectedRunCompletionBeforeJudgment(t *testing.T) {
	t.Parallel()
	for _, red := range []bool{false, true} {
		t.Run(map[bool]string{false: "green_jobs", true: "red_jobs"}[red], func(t *testing.T) {
			r := newStagingRig(t)
			r.g.noRuns = true
			r.step(t)
			s := r.first(t)
			r.g.noRuns = false
			r.g.runs = []mergebot.StagingRun{{GroupRun: mergebot.GroupRun{ID: 100, Attempt: 1, Completed: false}, Branch: s.Pushes[0].Ref}, {GroupRun: mergebot.GroupRun{ID: 101, Attempt: 1, Completed: true}, Branch: s.Pushes[0].Ref}}
			running := passingChecks()
			running[0] = check(1, mergebot.CIOKCheck, actionsApp, "")
			r.atStagingCommit(running, verdictStatus)
			if red {
				r.g.jobs[100], r.g.jobs[101] = redStagingJobs(), redStagingJobs()
			}
			r.step(t)
			s = r.first(t)
			if s.Verdict != "" || s.Pushes[0].Run != 100 || !s.Pushes[0].CompletedAt.IsZero() {
				t.Fatalf("staging = %+v; want run 100 bound, with no completion from run 101 and no verdict", s)
			}
			r.g.noRuns = true
			r.step(t)
			if s := r.first(t); s.Verdict != "" || !s.Pushes[0].CompletedAt.IsZero() {
				t.Fatalf("staging = %+v; a missing run observation became completion", s)
			}
			r.g.noRuns = false
			r.g.runs[0].Completed = true
			ended := passingChecks()
			want := mergebot.StagingPassed
			if red {
				// ci-ok failed in run 100, whose failed tests the bot reads (jobCheckRun).
				ended[0], want = check(100001, mergebot.CIOKCheck, actionsApp, "failure"), mergebot.StagingSplits
			}
			r.atStagingCommit(ended, verdictStatus)
			r.step(t)
			if got := r.first(t); got.Verdict != want || got.Pushes[0].CompletedAt.IsZero() {
				t.Fatalf("completed selected run = %+v; want %s after its completion; %s", got, want, r.logs.String())
			}
		})
	}
}

func TestStagingIncompleteRunStillRecoversAnOutsideCancel(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
	r.step(t)
	r.g.noRuns = true
	r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "completed", Conclusion: "cancelled"}}
	r.step(t)
	if s := r.first(t); len(s.Pushes) != 2 || s.Pushes[1].Reason != mergebot.PushOutsideCancel {
		t.Fatalf("run-completion wait delayed recovery: %+v", s)
	}
}

type noStagingCompletionStamp struct{ mergebot.StagingStore }

func (noStagingCompletionStamp) RecordStagingCompletion(context.Context, string, uuid.UUID, int, int64) (bool, error) {
	return false, nil
}
func TestStagingDoesNotJudgeAnUnstampedCompletedRun(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.b.Stagings = noStagingCompletionStamp{r.s}
	r.step(t)
	if s := r.first(t); s.Verdict != "" || !s.Pushes[0].CompletedAt.IsZero() {
		t.Fatalf("unstamped completed run received a verdict: %+v", s)
	}
	r.b.Stagings = r.s
	r.step(t)
	if s := r.first(t); s.Verdict != mergebot.StagingPassed || s.Pushes[0].CompletedAt.IsZero() {
		t.Fatalf("positive completion stamp did not permit judgment: %+v", s)
	}
}
