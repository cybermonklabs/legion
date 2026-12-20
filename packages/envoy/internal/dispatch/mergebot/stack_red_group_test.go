package mergebot_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// xTest is a failed test whose inputs only #2's change reaches among the staging rig's members
// (stagingReads.Changes: #2 changes pkg/x.go, every other member other/<n>.go).
var xTest = map[string][]string{"//pkg:x_test": {"pkg/BUILD.bazel", "pkg/x.go"}}

// zTest is a failed test whose inputs no member of the staging rig reaches.
var zTest = map[string][]string{"//z:z_test": {"z/BUILD.bazel", "z/z.go"}}

// redGroupRig is the staging rig with group members, its run red, and failed-target files
// complete or not that name targets.
func redGroupRig(t *testing.T, members []mergebot.Member, complete bool, targets map[string][]string) *stagingRig {
	t.Helper()
	r := newStagingRig(t)
	r.group.Members = members
	r.recordGroup(t)
	r.g.jobs[100] = redStagingJobs()
	r.g.failures[100] = mergebot.RunFailures{Jobs: failureEntries(failedTargets(t, complete, targets))}
	return r
}

// stack is a stack's unit of the given numbers, bottom first, as a staging holds it.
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

// stagingDeparture is one departure of a staging as a case expects it: its number, reason and
// test, and whether later groups leave its head out.
type stagingDeparture struct {
	number       int
	reason, test string
	excluded     bool
}

// requireDepartures fails t unless the rig's first staging ended with verdict and its departures,
// in number order, are want.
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

// requireLeft fails t unless the rig's first staging ended with verdict and its departures are
// numbers, in number order, each with reason and test, and each departed head is excluded from
// later groups.
func requireLeft(t *testing.T, r *stagingRig, verdict mergebot.StagingVerdict, reason, test string, numbers ...int) {
	t.Helper()
	var want []stagingDeparture
	for _, n := range numbers {
		want = append(want, stagingDeparture{n, reason, test, true})
	}
	requireDepartures(t, r, verdict, want...)
}

// A group of one member cannot split. On readable evidence that is not complete, with no member
// named alone, the member leaves with that reason and its failed tests, and later groups leave its
// head out. A bot that keeps the member, holds it with an unknown cause or sends it to the queue
// fails.
func TestMergeBotRedGroupASingleMemberOnIncompleteEvidenceLeaves(t *testing.T) {
	t.Parallel()
	r := redGroupRig(t, []mergebot.Member{{Number: 1, Head: "head-1"}}, false, zTest)
	r.step(t)
	requireLeft(t, r, mergebot.StagingLeaves, mergebot.LeftFailedAlone, "//z:z_test", 1)
}

// A group of one stack's unit cannot split. On readable evidence that is not complete, with no
// layer named alone, the whole unit leaves, whether no layer or several reach the failed test.
// A bot that removes only part of the unit, or holds it, fails.
func TestMergeBotRedGroupAOneUnitGroupOnIncompleteEvidenceLeavesWhole(t *testing.T) {
	t.Parallel()
	t.Run("no layer reaches the failed test", func(t *testing.T) {
		t.Parallel()
		r := redGroupRig(t, stack(1, 3, 4), false, zTest)
		r.step(t)
		requireLeft(t, r, mergebot.StagingLeaves, mergebot.LeftFailedAlone, "//z:z_test", 1, 3, 4)
	})
	t.Run("several layers reach the failed test", func(t *testing.T) {
		t.Parallel()
		r := redGroupRig(t, stack(1, 3, 4), false, xTest)
		r.b.StagingGitHub = allReachedStagingChanges{r.g}
		r.step(t)
		requireLeft(t, r, mergebot.StagingLeaves, mergebot.LeftFailedAlone, "//pkg:x_test", 1, 3, 4)
	})
}

// In a group of one stack's unit, a layer the failed test names alone leaves first, even on
// evidence that is not complete: the named middle layer leaves for its own failure, the layer
// above it leaves with it, told that its layer below left and with its head not excluded, and
// the layer below runs once more. A bot that removes the whole unit, keeps a layer above the
// named one, or leaves it with no departure, fails.
func TestMergeBotStackANamedMiddleLayerOfOneUnitLeavesWithTheLayersAboveIt(t *testing.T) {
	t.Parallel()
	namedMiddleLayerLeavesFirst(t)
}

// c-red's run selects this name for the same case: a named layer leaves before the whole unit.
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
	r.g.jobs[200] = greenStagingJobs()
	r.step(t)
	all := r.all(t)
	if len(all) != 2 || !slices.Equal(stagedNumbers(all[1]), []int{1}) {
		t.Fatalf("the stagings are %+v; want the layer below #2 to run once more alone", all)
	}
}

// A layer whose layer below leaves a staging for a conflict leaves with it, told so, with its head
// not excluded; the layer below the conflict stays out of the departures. A bot that drops the
// layer above without a departure fails.
func TestMergeBotStackALayerAboveAConflictLeavesWithIt(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.group.Members = stack(1, 2, 3)
	r.recordGroup(t)
	r.builder.conflict = &conflicts.StageConflict{Number: 2, Files: []string{"pkg/x.go"}}
	r.step(t)
	requireDepartures(t, r, mergebot.StagingConflict,
		stagingDeparture{2, mergebot.LeftConflict, "pkg/x.go", true}, stagingDeparture{3, mergebot.LeftLayerBelow, "#2", false})
}

// stagedNumbers is the numbers of s's members, in order.
func stagedNumbers(s mergebot.Staging) []int {
	var out []int
	for _, m := range s.Members {
		out = append(out, m.Number)
	}
	return out
}

// A group of one member, or of one unit, that fails with an unknown cause has run alone on main:
// every staging is built on its group's base, main's head as the window read it. It ends with an
// unknown-cause hold and no departure; and when its run names it alone instead, it leaves for its
// own failure and is not held. A bot that holds a member its run names fails.
func TestMergeBotRedGroupAnUnknownCauseHoldsAOneMemberGroupAfterItsRunAloneOnMain(t *testing.T) {
	t.Parallel()
	unknownCauseHoldsAfterARunAloneOnMain(t)
}

// c-stack's run selects this name for the same case, with its one-unit group.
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

// A split in halves keeps each unit whole: of a unit of 3 layers and 2 plain pull requests, the
// halves nearest the midpoint by count that split no unit are the unit and the two others. A bot
// that cuts at the midpoint by member, inside the unit, fails.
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
