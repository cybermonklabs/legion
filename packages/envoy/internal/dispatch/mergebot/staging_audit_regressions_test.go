package mergebot_test

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

type allReachedStagingChanges struct{ *stagingReads }

func (g allReachedStagingChanges) Changes(_ context.Context, _ string, n int, _ string) (mergebot.MemberChange, error) {
	return mergebot.MemberChange{Number: n, Files: []string{"pkg/x.go"}}, nil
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
	if slices.ContainsFunc(left, func(row mergebot.StagingLeftTold) bool { return row.Staging == all[count-1].ID }) {
		t.Fatalf("unknown result wrote departure rows: %+v", left)
	}
	excluded, err := r.s.ExcludedHeads(t.Context(), stagingRepo, all[count-1].Members)
	if err != nil || len(excluded) != 0 {
		t.Fatalf("unknown result excluded heads: %+v, %v", excluded, err)
	}
}

func requireFailedAloneStaging(t *testing.T, r *stagingRig, count int) {
	t.Helper()
	all := r.all(t)
	if len(all) != count || all[count-1].Verdict != mergebot.StagingLeaves {
		t.Fatalf("the unit's run alone did not leave it: %+v; %s", all, r.logs.String())
	}
	excluded, err := r.s.ExcludedHeads(t.Context(), stagingRepo, all[count-1].Members)
	if err != nil || len(excluded) != len(all[count-1].Members) {
		t.Fatalf("a unit that failed alone kept its heads in later groups: %+v, %v", excluded, err)
	}
}

func TestStagingUnknownUnitRunsOnceMoreAlone(t *testing.T) {
	t.Parallel()
	t.Run("leaves_when_that_run_fails", func(t *testing.T) {
		r := newStagingRig(t)
		r.group.Members = r.group.Members[:1]
		r.recordGroup(t)
		r.g.everyRun(redStagingJobs())
		r.step(t)
		requireUnknownStaging(t, r, 1)
		r.step(t)
		requireFailedAloneStaging(t, r, 2)
		for range 4 {
			r.step(t)
		}
		if got := len(r.all(t)); got != 2 {
			t.Fatalf("a unit that failed alone was staged again at its heads: %d", got)
		}
		r.group.Members[0].Head = "new-head"
		r.recordGroup(t)
		r.step(t)
		requireUnknownStaging(t, r, 3)
	})
	t.Run("passes_when_that_run_passes", func(t *testing.T) {
		r := newStagingRig(t)
		r.group.Members = r.group.Members[:1]
		r.recordGroup(t)
		r.g.everyRun(redStagingJobs())
		r.step(t)
		requireUnknownStaging(t, r, 1)
		r.g.everyRun(greenStagingJobs())
		r.step(t)
		if all := r.all(t); len(all) != 2 || all[1].Verdict != mergebot.StagingPassed {
			t.Fatalf("the unit's passing run alone did not pass: %+v", all)
		}
	})
	t.Run("runs_alone_out_of_a_larger_group", func(t *testing.T) {
		r := newStagingRig(t)
		r.group.Members = r.group.Members[:1]
		r.recordGroup(t)
		r.g.everyRun(redStagingJobs())
		r.step(t)
		requireUnknownStaging(t, r, 1)
		r.group.Members = append(r.group.Members, mergebot.Member{Number: 2, Head: "head-2"})
		r.recordGroup(t)
		r.g.everyRun(greenStagingJobs())
		r.step(t)
		all := r.all(t)
		if len(all) != 2 || len(all[1].Members) != 1 || all[1].Members[0].Number != 1 {
			t.Fatalf("the unknown unit did not run alone before the larger group: %+v", all)
		}
	})
	t.Run("another_unit_between_keeps_the_count", func(t *testing.T) {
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
		r.step(t)
		requireFailedAloneStaging(t, r, 3)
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
