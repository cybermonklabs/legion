package mergebot_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func TestStagingRecoveryPreservesRetryEvidence(t *testing.T) {
	t.Parallel()
	t.Run("control_wrong_key_without_cancel_is_rejected", func(t *testing.T) { retryPass(t, strings.Repeat("b", 64), false, mergebot.StagingLeaves) })
	for _, tc := range []struct {
		name, key      string
		cached, passed bool
	}{
		{name: "no_execution"},
		{name: "another_key", key: strings.Repeat("b", 64)},
		{name: "cached", key: strings.Repeat("a", 64), cached: true},
		{name: "same_executed_key", key: strings.Repeat("a", 64), passed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, _ := retryRig(t)
			requireRetry(t, r)
			r.g.jobs[200] = []mergebot.RunJob{{Name: "shard", Status: "completed", Conclusion: "cancelled"}}
			r.g.jobs[300] = greenStagingJobs()
			if tc.key != "" {
				r.g.executed[300] = []mergebot.ExecutedTarget{{Label: "//pkg:x_test", Status: "PASSED", Spawns: []mergebot.ExecutedSpawn{{Key: tc.key, CacheHit: tc.cached}}}}
			}
			for range 3 {
				r.step(t)
			}
			s := r.first(t)
			if len(s.Pushes) != 3 || s.Pushes[2].Reason != mergebot.PushOutsideCancel || len(s.Pushes[2].Retry) != 1 {
				t.Fatalf("recovery lost the retry obligation: %+v", s)
			}
			if pair := s.Pushes[2].Retry[0]; pair.Target != "//pkg:x_test" || pair.Key != strings.Repeat("a", 64) || len(pair.Members) != 1 || pair.Members[0] != 2 {
				t.Fatalf("recovery changed the retry obligation: %+v", pair)
			}
			want := mergebot.StagingLeaves
			if tc.passed {
				want = mergebot.StagingPassed
			}
			if s.Verdict != want {
				t.Fatalf("recovered retry verdict = %s; want %s", s.Verdict, want)
			}
		})
	}
}
