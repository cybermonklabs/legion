package mergebot_test

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func TestStagingRecoveryPreservesRetryEvidence(t *testing.T) {
	t.Parallel()
	t.Run("control_wrong_key_without_cancel_is_rejected", func(t *testing.T) { retryPass(t, strings.Repeat("b", 64), false, mergebot.StagingLeaves) })
	for _, tc := range []struct {
		name, key, reason            string
		cached, passed, previousPass bool
	}{
		{name: "no_execution"},
		{name: "another_key", key: strings.Repeat("b", 64)},
		{name: "cached", key: strings.Repeat("a", 64), cached: true},
		{name: "same_executed_key", key: strings.Repeat("a", 64), passed: true},
		{name: "cached_after_own_pass_outside_cancel", key: strings.Repeat("a", 64), cached: true, passed: true, previousPass: true},
		{name: "cached_after_own_pass_runs_again", key: strings.Repeat("a", 64), cached: true, passed: true, previousPass: true, reason: mergebot.PushRunsAgain},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, _ := retryRig(t)
			requireRetry(t, r)
			r.g.jobs[200] = []mergebot.RunJob{{Name: "shard", Status: "completed", Conclusion: "cancelled"}}
			r.g.jobs[300] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
			if tc.previousPass {
				r.g.executed[200] = []mergebot.ExecutedTarget{{Label: "//pkg:x_test", Status: "PASSED", Spawns: []mergebot.ExecutedSpawn{{Key: strings.Repeat("a", 64)}}}}
			}
			if tc.reason == mergebot.PushRunsAgain {
				r.g.jobs[200] = append(redStagingJobs(), mergebot.RunJob{Name: "stopped sibling", Status: "completed", Conclusion: "cancelled"})
				file := []byte(`{"version":1,"complete":true,"global_names":["MODULE.bazel"],"global_suffixes":[".bzl"],"global_dirs":[".github/workflows"],"packages":["","unrelated"],"targets":[{"label":"//unrelated:y_test","status":"FAILED","inputs":["unrelated/BUILD.bazel","unrelated/y.go"]}]}`)
				r.g.failures[200] = mergebot.RunFailures{Jobs: failureEntries(file), Cancelled: true}
			}
			if tc.key != "" {
				r.g.executed[300] = []mergebot.ExecutedTarget{{Label: "//pkg:x_test", Status: "PASSED", Spawns: []mergebot.ExecutedSpawn{{Key: tc.key, CacheHit: tc.cached}}}}
			}
			r.step(t)
			r.b = &mergebot.Bot{Modes: r.b.Modes, Store: r.s, Stagings: r.s, StagingGitHub: r.g, StagingDispatch: r.d, Builder: r.builder, Tokens: r.tokens, Flaky: r.b.Flaky, Log: r.b.Log}
			r.g.jobs[300] = greenStagingJobs()
			r.step(t)
			s := r.first(t)
			reason := tc.reason
			if reason == "" {
				reason = mergebot.PushOutsideCancel
			}
			if len(s.Pushes) != 3 || s.Pushes[2].Reason != reason || len(s.Pushes[2].Retry) != 1 {
				t.Fatalf("recovery lost the retry obligation: %+v", s)
			}
			if pair := s.Pushes[2].Retry[0]; pair.Target != "//pkg:x_test" || pair.Key != strings.Repeat("a", 64) || len(pair.Members) != 1 || pair.Members[0] != 2 {
				t.Fatalf("recovery changed the retry obligation: %+v", pair)
			}
			want := mergebot.StagingLeaves
			if tc.cached && !tc.previousPass {
				want = mergebot.StagingVerdict("retry_unproven")
			}
			if tc.passed {
				want = mergebot.StagingPassed
			}
			if s.Verdict != want {
				t.Fatalf("recovered retry verdict = %s; want %s", s.Verdict, want)
			}
			if left := recoveryLeft(t, r); (want == mergebot.StagingPassed || want == mergebot.StagingVerdict("retry_unproven")) && len(left) != 0 {
				t.Fatalf("a green recovered retry fabricated blame: %+v", left)
			}
		})
	}
}

func TestStagingUnknownUnitNeverInventsBlame(t *testing.T) {
	t.Parallel()
	t.Run("control_independent_members_split", func(t *testing.T) {
		r := newStagingRig(t)
		r.g.jobs[100] = redStagingJobs()
		r.step(t)
		if got := r.first(t).Verdict; got != mergebot.StagingSplits {
			t.Fatalf("independent unknown verdict = %s", got)
		}
	})
	for _, tc := range []struct {
		name           string
		stacked, known bool
	}{{name: "singleton"}, {name: "stacked", stacked: true}, {name: "known_shared_target", stacked: true, known: true}} {
		t.Run(tc.name, func(t *testing.T) {
			r := newStagingRig(t)
			r.group.Members = r.group.Members[:1]
			if tc.stacked {
				r.group.Members = append(r.group.Members, mergebot.Member{Number: 2, Head: "head-2", Lower: 1})
			}
			r.recordGroup(t)
			r.g.jobs[100] = redStagingJobs()
			if tc.known {
				r.g.failures[100] = mergebot.RunFailures{Jobs: failureEntries(stagingFile(t, "staging-failed-targets.json"))}
				r.b.StagingGitHub = allReachedStagingChanges{r.g}
			}
			r.step(t)
			requireUnknownStaging(t, r, 1)
		})
	}
}

func requireUnknownStaging(t *testing.T, r *stagingRig, count int) {
	t.Helper()
	all := r.all(t)
	if len(all) != count || string(all[count-1].Verdict) != "unknown" {
		t.Fatalf("unknown unit became blame or was not staged: %+v; %s", all, r.logs.String())
	}
	left, err := r.s.DayStagingLeft(t.Context(), stagingRepo, all[count-1].StartedAt)
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 0 {
		t.Fatalf("unknown result wrote departure rows: %+v", left)
	}
	excluded, err := r.s.ExcludedHeads(t.Context(), stagingRepo, all[count-1].Members)
	if err != nil || len(excluded) != 0 {
		t.Fatalf("unknown result excluded heads: %+v, %v", excluded, err)
	}
}

func TestStagingUnknownUnitHoldsTheBaseThenStopsAfterThree(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.group.Members = r.group.Members[:1]
	r.recordGroup(t)
	r.g.everyRun(redStagingJobs())
	for n := range 3 {
		r.group.BaseSHA = string(rune('a' + n))
		r.recordGroup(t)
		r.step(t)
		requireUnknownStaging(t, r, n+1)
		for range 4 {
			r.step(t)
		}
		requireUnknownStaging(t, r, n+1)
	}
	r.group.BaseSHA = "fourth-base"
	r.recordGroup(t)
	for range 4 {
		r.step(t)
	}
	requireUnknownStaging(t, r, 3)
	r.group.Members[0].Head = "new-head"
	r.recordGroup(t)
	r.step(t)
	requireUnknownStaging(t, r, 4)
}

func TestStagingUnknownUnitHoldSurvivesAnotherUnit(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.group.Members = r.group.Members[:1]
	r.recordGroup(t)
	r.g.everyRun(redStagingJobs())
	r.step(t)
	requireUnknownStaging(t, r, 1)
	r.group.Members = []mergebot.Member{{Number: 9, Head: "head-9"}}
	r.recordGroup(t)
	r.g.everyRun(greenStagingJobs())
	r.step(t)
	r.group.Members = []mergebot.Member{{Number: 1, Head: "head-1"}}
	r.recordGroup(t)
	r.g.everyRun(redStagingJobs())
	for range 4 {
		r.step(t)
	}
	if got := len(r.all(t)); got != 2 {
		t.Fatalf("unchanged unknown unit restaged after another unit: %d", got)
	}
	r.group.BaseSHA = "new-main"
	r.recordGroup(t)
	r.step(t)
	requireUnknownStaging(t, r, 3)
}

type allReachedStagingChanges struct{ *stagingReads }

func (g allReachedStagingChanges) Changes(_ context.Context, _ string, n int, _ string) (mergebot.MemberChange, error) {
	return mergebot.MemberChange{Number: n, Files: []string{"pkg/x.go"}}, nil
}

func TestStagingUnknownUnitHoldAppliesInsideLargerCandidates(t *testing.T) {
	t.Parallel()
	t.Run("singleton_keeps_other_unit_ready", func(t *testing.T) {
		r := newStagingRig(t)
		r.group.Members = r.group.Members[:1]
		r.recordGroup(t)
		r.g.jobs[100] = redStagingJobs()
		r.step(t)
		requireUnknownStaging(t, r, 1)
		r.group.Members = append(r.group.Members, mergebot.Member{Number: 2, Head: "head-2"})
		r.recordGroup(t)
		r.g.jobs[100] = greenStagingJobs()
		r.step(t)
		all := r.all(t)
		if len(all) != 2 || len(all[1].Members) != 1 || all[1].Members[0].Number != 2 {
			t.Fatalf("held singleton was retested in a larger group: %+v", all)
		}
	})
	t.Run("held_chain_stops_new_upper_layer", func(t *testing.T) {
		r := newStagingRig(t)
		r.group.Members = r.group.Members[:2]
		r.group.Members[1].Lower = 1
		r.recordGroup(t)
		r.g.jobs[100] = redStagingJobs()
		r.step(t)
		requireUnknownStaging(t, r, 1)
		r.group.Members = append(r.group.Members, mergebot.Member{Number: 3, Head: "head-3", Lower: 2})
		r.recordGroup(t)
		r.step(t)
		requireUnknownStaging(t, r, 1)
		r.group.BaseSHA = "new-main"
		r.recordGroup(t)
		r.g.jobs[100] = greenStagingJobs()
		r.step(t)
		if all := r.all(t); len(all) != 2 || len(all[1].Members) != 3 {
			t.Fatalf("main move did not release the chain: %+v", all)
		}
	})
	t.Run("strict_part_is_different_work", func(t *testing.T) {
		r := newStagingRig(t)
		r.group.Members = r.group.Members[:3]
		r.group.Members[1].Lower = 1
		r.group.Members[2].Lower = 2
		r.recordGroup(t)
		r.g.jobs[100] = redStagingJobs()
		r.step(t)
		requireUnknownStaging(t, r, 1)
		r.group.Members = r.group.Members[:2]
		r.recordGroup(t)
		r.g.jobs[100] = greenStagingJobs()
		r.step(t)
		if all := r.all(t); len(all) != 2 || len(all[1].Members) != 2 {
			t.Fatalf("a strict part inherited the larger unit's hold: %+v", all)
		}
	})
}
