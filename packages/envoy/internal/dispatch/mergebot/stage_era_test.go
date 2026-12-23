package mergebot_test

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// stageEraMembers is n plain pull requests, numbered from 1, each at head-<number>.
func stageEraMembers(n int) []mergebot.Member {
	members := make([]mergebot.Member, n)
	for i := range members {
		members[i] = mergebot.Member{Number: i + 1, Head: fmt.Sprintf("head-%d", i+1)}
	}
	return members
}

// moveToLandAtSizeTwo moves the rig's repository to land with a group size of 2: the window's
// next group holds members, in rank order, and leaves the rest of the stage-era members out
// beyond the size.
func moveToLandAtSizeTwo(t *testing.T, r *stagingRig, members []mergebot.Member, leftOut []mergebot.LeftOut) {
	t.Helper()
	r.b.Modes[stagingRepo] = mergebot.ModeLand
	r.group.Members, r.group.LeftOut, r.group.Size, r.group.Mode = members, leftOut, 2, mergebot.ModeLand
	r.recordGroup(t)
}

// Land lands only a staging it started itself. A staging that stage mode started, built at stage's
// group size, is running when the repository moves to land at size 2: it passes and ends with no
// landing, and the first landing is the fresh staging land then starts from the group at the new
// size. When the stage-era staging held exactly the land group's contents, land stages them again
// rather than taking stage's result for its own.
func TestMergeBotLandsDirectOnlyAStagingStartedInLandMode(t *testing.T) {
	for _, stageSize := range []int{8, 2} {
		t.Run(fmt.Sprintf("a stage staging of %d", stageSize), func(t *testing.T) {
			r := newStagingRig(t)
			r.group.Members, r.group.Size = stageEraMembers(stageSize), stageSize
			r.recordGroup(t)
			g := wireLandingGitHub(r)
			r.g.mu.Lock()
			r.g.jobs[100] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, HeadSHA: "sha", Status: "in_progress"}}
			r.g.mu.Unlock()
			r.step(t)
			stage := r.first(t)
			if stage.StartedMode != mergebot.ModeStage || len(stage.Members) != stageSize || stage.Verdict != "" || !stage.EndedAt.IsZero() {
				t.Fatalf("control: the stage staging is not running at the mode change: %+v", stage)
			}

			var beyond []mergebot.LeftOut
			for _, m := range r.group.Members[2:] {
				beyond = append(beyond, mergebot.LeftOut{Number: m.Number, Head: m.Head, Reason: mergebot.LeftOutBeyondSize})
			}
			moveToLandAtSizeTwo(t, r, r.group.Members[:2], beyond)
			g.members = 2
			r.g.mu.Lock()
			delete(r.g.jobs, 100)
			r.g.mu.Unlock()
			for range 4 {
				r.step(t)
			}

			all := r.all(t)
			if len(all) != 2 {
				t.Fatalf("stagings = %+v; want the stage staging and one land staging; logs %s", all, r.logs.String())
			}
			stage, land := all[0], all[1]
			var journalled int
			if err := r.p.QueryRow(t.Context(), `select count(*) from merge_bot_merges where repo=$1 and staging=$2`, stagingRepo, stage.ID).Scan(&journalled); err != nil {
				t.Fatal(err)
			}
			if stage.Verdict != mergebot.StagingPassed || stage.EndedAt.IsZero() || journalled != 0 {
				t.Fatalf("the stage staging did not end with no landing: %+v, %d journal rows", stage, journalled)
			}
			var discarded bool
			if err := r.p.QueryRow(t.Context(), `select discarded_at is not null from merge_bot_stagings where repo=$1 and id=$2`, stagingRepo, land.ID).Scan(&discarded); err != nil {
				t.Fatal(err)
			}
			if land.StartedMode != mergebot.ModeLand || land.HalfOf != uuid.Nil || !sameMembers(land.Members, r.group.Members) ||
				land.Verdict != mergebot.StagingPassed || land.EndedAt.IsZero() || discarded {
				t.Fatalf("the first landing is not the fresh two-member land staging: %+v (discarded %t); logs %s", land, discarded, r.logs.String())
			}
			if want := []string{"merge #1 head-1", "merge #2 head-2"}; !slices.Equal(g.merges(), want) || g.commits[g.main].Tree != "tree" {
				t.Fatalf("merges = %v, main tree %q; want %v onto the tested tree", g.merges(), g.commits[g.main].Tree, want)
			}
		})
	}
}

// sameMembers is whether a and b hold the same pull requests at the same heads, each on the same
// lower layer, in the same order.
func sameMembers(a, b []mergebot.Member) bool {
	return slices.EqualFunc(a, b, func(a, b mergebot.Member) bool {
		return a.Number == b.Number && a.Head == b.Head && a.Lower == b.Lower
	})
}

// halfConsumption is the split's consumed half ordinals and the reason recorded for each.
func halfConsumption(t *testing.T, r *stagingRig, split uuid.UUID) ([]int, map[string]string) {
	t.Helper()
	var consumed []int
	var reasons map[string]string
	if err := r.p.QueryRow(t.Context(), `select consumed_halves,consumed_half_reasons from merge_bot_stagings where repo=$1 and id=$2`, stagingRepo, split).Scan(&consumed, &reasons); err != nil {
		t.Fatal(err)
	}
	slices.Sort(consumed)
	return consumed, reasons
}

// At land's first pass, each unconsumed half of a split that stage mode started is consumed with
// the reason stage_era, and land starts no staging from it: stage cut it at its own group size.
// Its members go back to the group as ordinary candidates, their exclusions and cooldowns kept and
// a stack unit whole, and no run is cancelled, so land's first staging is built at the new size
// from the ranked candidates. A split of exactly the land group's contents is staged again whole.
func TestMergeBotLandsDirectSettlesStageEraHalves(t *testing.T) {
	t.Parallel()
	t.Run("an eight-member split in halves of four", func(t *testing.T) {
		t.Parallel()
		r := newStagingRig(t)
		r.group.Members, r.group.Size = stageEraMembers(8), 8
		r.group.Members[5].Lower = 5
		r.recordGroup(t)
		for _, m := range r.group.Members {
			r.g.pull[m.Number] = mergebot.PullRequestState{Head: m.Head}
		}
		r.g.jobs[100] = redStagingJobs()
		r.step(t)
		split := r.first(t)
		if split.StartedMode != mergebot.ModeStage || split.EndedAt.IsZero() || split.Verdict != mergebot.StagingSplits ||
			!reflect.DeepEqual(split.Halves, [][]int{{1, 2, 3, 4}, {5, 6, 7, 8}}) || len(split.ConsumedHalves) != 0 {
			t.Fatalf("control: stage did not end in two unconsumed halves of four: %+v; logs %s", split, r.logs.String())
		}
		// Stage-era facts about the members: #1's head left in a conflict, so it stays out, and #2
		// alone stalled, so it cools down.
		conflict := mergebot.Staging{Repo: stagingRepo, ID: uuid.Must(uuid.NewV7()), Group: r.group.ID, BaseSHA: r.group.BaseSHA, Members: r.group.Members[:1], StartedMode: mergebot.ModeStage}
		if ok, err := r.s.StartStaging(t.Context(), conflict, nil); err != nil || !ok {
			t.Fatal(ok, err)
		}
		left := []mergebot.StagingLeft{{Repo: stagingRepo, Staging: conflict.ID, Number: 1, Head: "head-1", Reason: mergebot.LeftConflict, Test: "pkg/x.go"}}
		if ok, err := r.s.EndStaging(t.Context(), stagingRepo, conflict.ID, 0, 0, mergebot.StagingConflict, left, nil, mergebot.ModeStage); err != nil || !ok {
			t.Fatal(ok, err)
		}
		stalled := mergebot.Staging{Repo: stagingRepo, ID: uuid.Must(uuid.NewV7()), Group: r.group.ID, BaseSHA: r.group.BaseSHA, Members: r.group.Members[1:2], StartedMode: mergebot.ModeStage}
		if ok, err := r.s.StartStaging(t.Context(), stalled, nil); err != nil || !ok {
			t.Fatal(ok, err)
		}
		if ok, err := r.s.EndStalledStaging(t.Context(), stagingRepo, stalled.ID, stalled.Progress(), "temporary worker outage", mergebot.ModeStage); err != nil || !ok {
			t.Fatal(ok, err)
		}

		// Land ranks #1, #2 and the stack #5 < #6 first; at size 2 the window's group leaves #1 out
		// for its departure and closes after the stack.
		m := r.group.Members
		leftOut := []mergebot.LeftOut{{Number: 1, Head: "head-1", Reason: mergebot.LeftOutLeftStaging}}
		for _, n := range []int{3, 4, 7, 8} {
			leftOut = append(leftOut, mergebot.LeftOut{Number: n, Head: m[n-1].Head, Reason: mergebot.LeftOutBeyondSize})
		}
		moveToLandAtSizeTwo(t, r, []mergebot.Member{m[1], m[4], m[5]}, leftOut)
		holdNewStagings(r)
		r.step(t)
		r.step(t)

		all := r.all(t)
		land := all[len(all)-1]
		if land.ID == stalled.ID || land.HalfOf != uuid.Nil || land.StartedMode != mergebot.ModeLand || !sameMembers(land.Members, m[4:6]) {
			t.Fatalf("land's first staging is not the stack #5 < #6 from the group: %+v; logs %s", land, r.logs.String())
		}
		if len(all) != 4 || slices.ContainsFunc(all, func(s mergebot.Staging) bool { return s.HalfOf == split.ID }) {
			t.Fatalf("land started a staging from a stage-era half, or more than one: %+v", all)
		}
		if consumed, reasons := halfConsumption(t, r, split.ID); !slices.Equal(consumed, []int{1, 2}) || !maps.Equal(reasons, map[string]string{"1": "stage_era", "2": "stage_era"}) {
			t.Fatalf("the stage-era halves read consumed %v with reasons %v; want both with stage_era", consumed, reasons)
		}
		excluded, err := r.s.ExcludedHeads(t.Context(), stagingRepo, m[:1])
		if err != nil || !slices.Equal(excluded[1], []string{"head-1"}) {
			t.Fatalf("#1's exclusion was lost: %v %v", excluded, err)
		}
		cooldown, err := r.s.StagingUnitCooldown(t.Context(), stagingRepo, m[1:2])
		if err != nil || !cooldown.Active {
			t.Fatalf("#2's cooldown was lost: %+v %v", cooldown, err)
		}
		var cancels int
		if err := r.p.QueryRow(t.Context(), `select count(*) from merge_bot_staging_cancels where repo=$1`, stagingRepo).Scan(&cancels); err != nil || cancels != 0 {
			t.Fatalf("settling the halves cancelled %d runs: %v", cancels, err)
		}
		if after, found, err := r.s.Staging(t.Context(), stagingRepo, split.ID); err != nil || !found || len(after.Pushes) != len(split.Pushes) {
			t.Fatalf("the split's pushes changed: %+v %t %v", after.Pushes, found, err)
		}
	})
	t.Run("a split of the land group's own contents", func(t *testing.T) {
		t.Parallel()
		r := newStagingRig(t)
		r.group.Members, r.group.Size = stageEraMembers(2), 2
		r.recordGroup(t)
		for _, m := range r.group.Members {
			r.g.pull[m.Number] = mergebot.PullRequestState{Head: m.Head}
		}
		r.g.jobs[100] = redStagingJobs()
		r.step(t)
		split := r.first(t)
		if split.StartedMode != mergebot.ModeStage || split.Verdict != mergebot.StagingSplits || !reflect.DeepEqual(split.Halves, [][]int{{1}, {2}}) {
			t.Fatalf("control: stage did not split #1 and #2: %+v; logs %s", split, r.logs.String())
		}
		moveToLandAtSizeTwo(t, r, r.group.Members, nil)
		holdNewStagings(r)
		r.step(t)

		all := r.all(t)
		if len(all) != 2 || all[1].HalfOf != uuid.Nil || all[1].StartedMode != mergebot.ModeLand || !sameMembers(all[1].Members, r.group.Members) {
			t.Fatalf("land did not stage #1 and #2 again whole: %+v; logs %s", all, r.logs.String())
		}
		if consumed, reasons := halfConsumption(t, r, split.ID); !slices.Equal(consumed, []int{1, 2}) || !maps.Equal(reasons, map[string]string{"1": "stage_era", "2": "stage_era"}) {
			t.Fatalf("the stage-era halves read consumed %v with reasons %v; want both with stage_era", consumed, reasons)
		}
	})
}
