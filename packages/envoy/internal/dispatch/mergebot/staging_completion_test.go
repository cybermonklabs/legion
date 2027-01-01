package mergebot_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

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
			if red {
				// GitHub's checks at the commit are the newest of each name, so both runs of the push
				// fail them.
				r.g.jobs[100], r.g.jobs[101] = redStagingJobs(), redStagingJobs()
			}
			r.step(t)
			s = r.first(t)
			if s.Verdict != "" {
				t.Fatalf("selected run was judged before its completion: %+v", s)
			}
			r.g.noRuns = true
			r.step(t)
			if r.first(t).Verdict != "" {
				t.Fatal("a missing run observation became completion")
			}
			r.g.noRuns = false
			r.g.runs[0].Completed = true
			r.step(t)
			want := mergebot.StagingPassed
			if red {
				want = mergebot.StagingSplits
			}
			if got := r.first(t).Verdict; got != want {
				t.Fatalf("completed selected run = %s; want %s; %s", got, want, r.logs.String())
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
