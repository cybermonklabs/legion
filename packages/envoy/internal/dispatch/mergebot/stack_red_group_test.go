package mergebot_test

import (
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

var xTest = map[string][]string{"//pkg:x_test": {"pkg/BUILD.bazel", "pkg/x.go"}}

var zTest = map[string][]string{"//z:z_test": {"z/BUILD.bazel", "z/z.go"}}

func redGroupRig(t *testing.T, members []mergebot.Member, complete bool, targets map[string][]string) *stagingRig {
	t.Helper()
	r := newStagingRig(t)
	r.group.Members = members
	r.recordGroup(t)
	r.g.jobs[100] = redStagingJobs()
	r.g.failures[100] = mergebot.RunFailures{Jobs: failureEntries(failedTargets(t, complete, targets))}
	return r
}

func stack(numbers ...int) []mergebot.Member {
	members := make([]mergebot.Member, len(numbers))
	for i, n := range numbers {
		members[i] = mergebot.Member{Number: n, Head: "head-" + string(rune('0'+n))}
		if i > 0 {
			members[i].Lower = numbers[i-1]
		}
	}
	return members
}

type stagingDeparture struct {
	number       int
	reason, test string
	excluded     bool
}

func requireDepartures(t *testing.T, r *stagingRig, verdict mergebot.StagingVerdict, want ...stagingDeparture) {
	t.Helper()
	s := r.first(t)
	excluded, err := r.s.ExcludedHeads(t.Context(), stagingRepo, s.Members)
	if err != nil {
		t.Fatal(err)
	}
	var got []stagingDeparture
	for _, l := range recoveryLeft(t, r) {
		got = append(got, stagingDeparture{l.Number, l.Reason, l.Test, slices.Contains(excluded[l.Number], l.Head)})
	}
	if s.Verdict != verdict || !slices.Equal(got, want) {
		t.Fatalf("the staging ended %q with departures %+v, want %q with %+v; %s", s.Verdict, got, verdict, want, r.logs.String())
	}
}

func requireDeparturesName(t *testing.T, r *stagingRig, want map[int][]int) {
	t.Helper()
	got := map[int][]int{}
	for _, l := range recoveryLeft(t, r) {
		got[l.Number] = l.Named
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the departures name %#v, want %#v", got, want)
	}
}

func requireLeft(t *testing.T, r *stagingRig, verdict mergebot.StagingVerdict, reason, test string, numbers ...int) {
	t.Helper()
	var want []stagingDeparture
	for _, n := range numbers {
		want = append(want, stagingDeparture{n, reason, test, true})
	}
	requireDepartures(t, r, verdict, want...)
}

func requireLeftAfterRunAlone(t *testing.T, r *stagingRig, test string, numbers ...int) {
	t.Helper()
	r.step(t)
	requireUnknownStaging(t, r, 1)
	r.g.jobs[200], r.g.failures[200] = r.g.jobs[100], r.g.failures[100]
	r.step(t)
	requireFailedAloneStaging(t, r, 2)
	var got []int
	for _, l := range recoveryLeft(t, r) {
		if l.Reason != mergebot.LeftFailedAlone || l.Test != test || l.Named != nil {
			t.Fatalf("departure %+v; want failed_alone for %s with names not known", l, test)
		}
		got = append(got, l.Number)
	}
	if !slices.Equal(got, numbers) {
		t.Fatalf("departures %v; want %v after the run alone on main failed", got, numbers)
	}
}

func TestMergeBotRedGroupASingleMemberOnIncompleteEvidenceLeaves(t *testing.T) {
	t.Parallel()
	r := redGroupRig(t, []mergebot.Member{{Number: 1, Head: "head-1"}}, false, zTest)
	requireLeftAfterRunAlone(t, r, "//z:z_test", 1)
}

func TestMergeBotRedGroupAOneUnitGroupOnIncompleteEvidenceLeavesWhole(t *testing.T) {
	t.Parallel()
	t.Run("no layer reaches the failed test", func(t *testing.T) {
		t.Parallel()
		r := redGroupRig(t, stack(1, 3, 4), false, zTest)
		requireLeftAfterRunAlone(t, r, "//z:z_test", 1, 3, 4)
	})
	t.Run("several layers reach the failed test", func(t *testing.T) {
		t.Parallel()
		r := redGroupRig(t, stack(1, 3, 4), false, xTest)
		r.b.StagingGitHub = allReachedStagingChanges{r.g}
		requireLeftAfterRunAlone(t, r, "//pkg:x_test", 1, 3, 4)
	})
}

// A stack whose lower layers ended with no known cause runs alone on main with the layer that
// became ready above them since, and leaves when that run fails too. A bot that matches only the
// exact unit that ended runs the grown stack beside another member, and splits again.
func TestMergeBotStackAnUnknownCauseHoldsTheStackWithANewLayerAboveIt(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.group.Members = stack(1, 2)
	r.recordGroup(t)
	r.g.jobs[100] = redStagingJobs()
	r.step(t)
	requireUnknownStaging(t, r, 1)
	r.group.Members = append(stack(1, 2, 3), mergebot.Member{Number: 4, Head: "head-4"})
	r.recordGroup(t)
	r.g.jobs[200] = redStagingJobs()
	r.step(t)
	if all := r.all(t); len(all) != 2 || !slices.Equal(stagedNumbers(all[1]), []int{1, 2, 3}) {
		t.Fatalf("the stagings are %+v; want the stack with its new layer to run alone; %s", all, r.logs.String())
	}
	requireFailedAloneStaging(t, r, 2)
	var got []int
	for _, l := range recoveryLeft(t, r) {
		if l.Reason != mergebot.LeftFailedAlone {
			t.Fatalf("departure %+v; want failed_alone", l)
		}
		got = append(got, l.Number)
	}
	if !slices.Equal(got, []int{1, 2, 3}) {
		t.Fatalf("departures %v; want the whole stack to leave after its run alone failed", got)
	}
}

func TestMergeBotStackANamedMiddleLayerOfOneUnitLeavesWithTheLayersAboveIt(t *testing.T) {
	t.Parallel()
	namedMiddleLayerLeavesFirst(t)
}

func TestMergeBotRedGroupANamedMiddleLayerOfOneUnitLeavesFirst(t *testing.T) {
	t.Parallel()
	namedMiddleLayerLeavesFirst(t)
}

func namedMiddleLayerLeavesFirst(t *testing.T) {
	t.Helper()
	r := redGroupRig(t, stack(1, 2, 3), false, xTest)
	r.step(t)
	requireDepartures(t, r, mergebot.StagingLeaves,
		stagingDeparture{2, mergebot.LeftOwnFailure, "//pkg:x_test", true}, stagingDeparture{3, mergebot.LeftLayerBelow, "#2", false})
	requireDeparturesName(t, r, map[int][]int{2: nil, 3: {2}})
	r.g.jobs[200] = greenStagingJobs()
	r.step(t)
	all := r.all(t)
	if len(all) != 2 || !slices.Equal(stagedNumbers(all[1]), []int{1}) {
		t.Fatalf("the stagings are %+v; want the layer below #2 to run once more alone", all)
	}
}

func TestMergeBotStackALayerAboveAConflictLeavesWithIt(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.group.Members = stack(1, 2, 3)
	r.recordGroup(t)
	r.builder.conflict = &conflicts.StageConflict{Number: 2, Files: []string{"pkg/x.go"}}
	r.step(t)
	requireDepartures(t, r, mergebot.StagingConflict,
		stagingDeparture{2, mergebot.LeftConflict, "pkg/x.go", true}, stagingDeparture{3, mergebot.LeftLayerBelow, "#2", false})
	requireDeparturesName(t, r, map[int][]int{2: nil, 3: {2}})
}

func stagedNumbers(s mergebot.Staging) []int {
	var out []int
	for _, m := range s.Members {
		out = append(out, m.Number)
	}
	return out
}

func TestMergeBotRedGroupAnUnknownCauseHoldsAOneMemberGroupAfterItsRunAloneOnMain(t *testing.T) {
	t.Parallel()
	unknownCauseHoldsAfterARunAloneOnMain(t)
}

func TestMergeBotStackAnUnknownCauseHoldsAOneUnitGroupAfterItsRunAloneOnMain(t *testing.T) {
	t.Parallel()
	unknownCauseHoldsAfterARunAloneOnMain(t)
}

func unknownCauseHoldsAfterARunAloneOnMain(t *testing.T) {
	t.Helper()
	for _, tc := range []struct {
		name    string
		members []mergebot.Member
	}{{"one member", []mergebot.Member{{Number: 1, Head: "head-1"}}}, {"one unit", stack(1, 3)}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newStagingRig(t)
			r.group.Members = tc.members
			r.recordGroup(t)
			r.g.jobs[100] = redStagingJobs()
			r.step(t)
			if s := r.first(t); s.BaseSHA != r.group.BaseSHA {
				t.Fatalf("the staging ran on %s, want its group's base %s", s.BaseSHA, r.group.BaseSHA)
			}
			requireUnknownStaging(t, r, 1)
		})
	}
	t.Run("its run names it", func(t *testing.T) {
		t.Parallel()
		r := redGroupRig(t, []mergebot.Member{{Number: 2, Head: "head-2"}}, true, xTest)
		r.step(t)
		requireLeft(t, r, mergebot.StagingLeaves, mergebot.LeftOwnFailure, "//pkg:x_test", 2)
	})
}

func TestMergeBotStackASplitInHalvesKeepsEachUnitWhole(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.group.Members = slices.Concat(stack(1, 2, 3), []mergebot.Member{{Number: 4, Head: "head-4"}, {Number: 5, Head: "head-5"}})
	r.recordGroup(t)
	r.g.jobs[100] = redStagingJobs()
	r.step(t)
	if got := r.first(t); got.Verdict != mergebot.StagingSplits || !slices.EqualFunc(got.Halves, [][]int{{1, 2, 3}, {4, 5}}, slices.Equal) {
		t.Fatalf("the staging ended %q with halves %v, want halves [[1 2 3] [4 5]]", got.Verdict, got.Halves)
	}
}
