package mergebot_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
)

func TestStagingSetupCannotRerunOtherUnsuccessfulConclusions(t *testing.T) {
	t.Parallel()
	for _, conclusion := range []string{"timed_out", "action_required", "startup_failure", "stale", "future_unknown_result"} {
		t.Run(conclusion, func(t *testing.T) {
			r := newStagingRig(t)
			holdRecoveryPushes(r)
			setupEvidence(t, r, "Set up Bazel", "conclusion:"+conclusion, false)
			r.step(t)
			st := r.first(t)
			if st.Verdict != mergebot.StagingSplits || len(st.Pushes) != 1 || len(st.Cancels) != 0 {
				t.Fatalf("setup recovery erased %s work: %+v", conclusion, st)
			}
		})
	}
}

func TestStagingTimedOutJobAloneKeepsItsNormalVerdict(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	jobs := redStagingJobs()
	jobs[2].Conclusion, jobs[2].FailedInGroupsStep = "timed_out", false
	r.g.jobs[100] = jobs
	r.step(t)
	if st := r.first(t); st.Verdict != mergebot.StagingSplits || len(st.Pushes) != 1 || len(st.Cancels) != 0 {
		t.Fatalf("timeout-alone control changed its normal verdict: %+v", st)
	}
}
