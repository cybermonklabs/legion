package mergebot_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func TestCarriedCachedRetryWithoutOwnEarlierProofHasNoAuthorityOrBlame(t *testing.T) {
	t.Parallel()
	for _, provenance := range []string{"older_row_without_field", "foreign_run", "current_run"} {
		t.Run(provenance, func(t *testing.T) {
			r, _ := retryRig(t)
			r.b.Modes[stagingRepo] = mergebot.ModeLand
			requireRetry(t, r)
			r.g.jobs[200] = []mergebot.RunJob{{Name: "stopped", Status: "completed", Conclusion: "cancelled"}}
			r.g.executed[200] = []mergebot.ExecutedTarget{{Label: "//pkg:x_test", Status: "PASSED", Spawns: []mergebot.ExecutedSpawn{{Key: strings.Repeat("a", 64)}}}}
			r.g.jobs[300] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
			r.step(t)
			before := r.first(t)
			if len(before.Pushes) != 3 || len(before.Pushes[2].Retry) != 1 || before.Pushes[2].Retry[0].PassedRun != 200 {
				t.Fatalf("executed pass provenance did not round-trip through the push intent: %+v", before)
			}
			switch provenance {
			case "older_row_without_field":
				if _, err := r.p.Exec(t.Context(), `update merge_bot_staging_pushes set retry=jsonb_set(retry,'{0}',(retry->0)-'PassedRun') where staging=$1 and n=3`, before.ID); err != nil {
					t.Fatal(err)
				}
			default:
				run := int64(999)
				if provenance == "current_run" {
					run = 300
				}
				if _, err := r.p.Exec(t.Context(), `update merge_bot_staging_pushes set retry=jsonb_set(retry,'{0,PassedRun}',to_jsonb($2::bigint)) where staging=$1 and n=3`, before.ID, run); err != nil {
					t.Fatal(err)
				}
			}
			r.g.jobs[300] = greenStagingJobs()
			r.g.executed[300] = []mergebot.ExecutedTarget{{Label: "//pkg:x_test", Status: "PASSED", Spawns: []mergebot.ExecutedSpawn{{Key: strings.Repeat("a", 64), CacheHit: true}}}}
			r.step(t)
			st := r.first(t)
			if st.Verdict != mergebot.StagingRetryUnproven || len(recoveryLeft(t, r)) != 0 {
				t.Fatalf("unproven cache evidence blamed a member or passed: %+v", st)
			}
			if _, err := r.s.NewMergeGroups(t.Context(), stagingRepo, 64); err != nil {
				t.Fatal(err)
			}
			var heads int
			if err := r.p.QueryRow(t.Context(), `select count(*) from merge_bot_tree_checks where staging=$1`, st.ID).Scan(&heads); err != nil || heads != 0 {
				t.Fatalf("unproven staging authorized %d head checks: %v", heads, err)
			}
			exact, prefix, hasExact, hasPrefix, err := r.s.PassedStagingFor(t.Context(), stagingRepo, st.Members, st.EndedAt)
			if err != nil || hasExact || hasPrefix {
				t.Fatalf("unproven staging supplied tree authority: %+v %+v %t %t %v", exact, prefix, hasExact, hasPrefix, err)
			}
			hold, err := r.s.StagingHold(t.Context(), stagingRepo, st.Members)
			if err != nil || hold.Count != 0 {
				t.Fatalf("unproven cache evidence held members: %+v %v", hold, err)
			}
			cooldown, err := r.s.StagingCooldown(t.Context(), stagingRepo, st.Members)
			if err != nil || cooldown.Active {
				t.Fatalf("unproven retry gained a cooldown: %+v %v", cooldown, err)
			}
			r.step(t)
			if all := r.all(t); len(all) < 2 {
				t.Fatal("retry_unproven suppressed immediate restaging")
			}
		})
	}
}
