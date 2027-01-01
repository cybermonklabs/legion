package mergebot_test

import (
	"context"
	"reflect"
	"slices"
	"strings"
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
	const numbered = "Retest PR #42"
	const noFile, shared, timeout = "the run has no failed-target file", "the failed targets do not identify a unique responsible member", `job "` + numbered + `" exceeded its execution time limit`
	for _, tc := range []struct {
		name                     string
		stacked, known, timedOut bool
		says                     string
		named                    map[int][]int
	}{
		{name: "singleton", says: noFile, named: map[int][]int{1: {}}},
		{name: "stacked", stacked: true, says: noFile, named: map[int][]int{1: {2}, 2: {1}}},
		{name: "known_shared_target", stacked: true, known: true, says: shared, named: map[int][]int{1: {2}, 2: {1}}},
		{name: "singleton_whose_numbered_job_timed_out", timedOut: true, says: timeout, named: map[int][]int{1: nil}},
		{name: "stacked_whose_numbered_job_timed_out", stacked: true, timedOut: true, says: timeout, named: map[int][]int{1: nil, 2: nil}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newStagingRig(t)
			r.b.Teller = nil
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
			if tc.timedOut {
				r.g.jobs[100] = append(r.g.jobs[100], mergebot.RunJob{Name: numbered, HeadSHA: "sha", Status: "completed", Conclusion: "timed_out", Steps: 1})
			}
			r.step(t)
			requireUnknownStaging(t, r, 1)
			requireUnknownNotices(t, r, tc.says, tc.named)
		})
	}
}

func requireUnknownNotices(t *testing.T, r *stagingRig, says string, want map[int][]int) {
	t.Helper()
	notices, err := r.s.UntoldLeft(t.Context(), stagingRepo, 10)
	if err != nil {
		t.Fatal(err)
	}
	named := map[int][]int{}
	for _, notice := range notices {
		if !strings.Contains(notice.Detail, says) {
			t.Errorf("the notice of #%d says %q, want %q", notice.Number, notice.Detail, says)
		}
		named[notice.Number] = notice.Named
	}
	if !reflect.DeepEqual(named, want) {
		t.Errorf("the notices name %#v, want %#v", named, want)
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
