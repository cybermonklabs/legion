package mergebot_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func TestStagingOnlyCIOKSetupFailureUsesInfrastructureRecovery(t *testing.T) {
	t.Parallel()
	for _, members := range []int{1, 4} {
		name := "group"
		if members == 1 {
			name = "single_unit"
		}
		t.Run(name, func(t *testing.T) {
			r := newStagingRig(t)
			if members == 1 {
				r.group.Members = r.group.Members[:1]
				r.recordGroup(t)
			}
			holdRecoveryPushes(r)
			reads := setupEvidence(t, r, "Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1", "ci_only", false)
			r.step(t)
			st := r.first(t)
			if st.Verdict != "" || len(st.Pushes) != 2 || st.Pushes[1].Reason != mergebot.PushOutsideCancel || st.Cancels[contracts.CIOKJob] != 1 {
				t.Fatalf("ci-ok setup failure was treated as test work: %+v", st)
			}
			for _, run := range []int64{200, 300} {
				reads.active = run
				r.step(t)
			}
			st = r.first(t)
			if st.Verdict != mergebot.StagingCancelledThrice || len(st.Pushes) != 3 || st.Cancels[contracts.CIOKJob] != 3 {
				t.Fatalf("ci-ok setup failure did not share the cancel bound: %+v", st)
			}
			hold, err := r.s.StagingHold(t.Context(), stagingRepo, st.Members)
			if err != nil || hold.Count != 0 {
				t.Fatalf("ci-ok infrastructure failure acquired a test-failure hold: %+v %v", hold, err)
			}
			for _, sent := range r.builder.sent {
				if sent.ExpectSHA != st.SHA {
					t.Fatalf("setup recovery changed the staging commit: %+v", sent)
				}
			}
		})
	}
}
