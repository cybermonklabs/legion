package mergebot_test

import (
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func TestStagingChangedLowerHeadConsumesTheEmptyHalfAndMakesProgress(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.group.Members[1].Lower = 1
	r.recordGroup(t)
	split := seedStagingSplit(t, r, [][]int{{1, 2}, {3, 4}})
	r.group.Members[0].Head = "new-lower-head"
	r.recordGroup(t)
	for range 3 {
		r.step(t)
	}
	all := r.all(t)
	if len(all) != 3 || len(all[1].Members) != 2 || all[1].Members[0].Number != 3 || len(all[2].Members) != 4 {
		t.Fatalf("empty stacked half blocked later half/latest group: %+v; %s", all, r.logs.String())
	}
	source, half, ok, err := r.s.NextHalf(t.Context(), stagingRepo, nil)
	if err != nil || ok {
		t.Fatalf("a consumed half returned again: %s %v %v %v", source.ID, half, ok, err)
	}
	var consumed []int
	if err := r.p.QueryRow(t.Context(), `select consumed_halves from merge_bot_stagings where id=$1`, split.ID).Scan(&consumed); err != nil || len(consumed) != 2 {
		t.Fatalf("split did not record both retirements: %v %v", consumed, err)
	}
}

func seedSelectionEnding(t *testing.T, r *stagingRig, members []mergebot.Member, base string, verdict mergebot.StagingVerdict, halves [][]int, left ...mergebot.StagingLeft) mergebot.Staging {
	t.Helper()
	s := mergebot.Staging{Repo: stagingRepo, ID: uuid.Must(uuid.NewV7()), Group: r.group.ID, BaseSHA: base, Members: members}
	if ok, err := r.s.StartStaging(t.Context(), s, nil); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if verdict == mergebot.StagingUnknown {
		if ok, err := r.s.EndUnknownStaging(t.Context(), stagingRepo, s.ID, 0, 0, "selection fixture: unknown cause", true, mergebot.ModeLand, nil); err != nil || !ok {
			t.Fatal(ok, err)
		}
	} else {
		if ok, err := r.s.EndStaging(t.Context(), stagingRepo, s.ID, 0, 0, verdict, left, halves, mergebot.ModeLand); err != nil || !ok {
			t.Fatal(ok, err)
		}
		if verdict == mergebot.StagingPassed || verdict == mergebot.StagingLands {
			if _, err := r.p.Exec(t.Context(), `update merge_bot_stagings set ended_at=tested_at where repo=$1 and id=$2`, stagingRepo, s.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	return s
}

func seedFailedAlone(t *testing.T, r *stagingRig, m mergebot.Member, base string) {
	t.Helper()
	seedSelectionEnding(t, r, []mergebot.Member{m}, base, mergebot.StagingLeaves, nil, mergebot.StagingLeft{Number: m.Number, Head: m.Head, Reason: mergebot.LeftFailedAlone})
}

// A half whose selection shrinks to a unit that must run alone on main starts that unit outside
// the half: the half stays pending, and its other members run as the half after it. A bot that
// starts the run alone as the half uses the half up, and its other members lose their place.
func TestStagingARunAloneLeavesItsHalfPending(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	split := seedStagingSplit(t, r, [][]int{{1, 2}, {3, 4}})
	seedSelectionEnding(t, r, r.group.Members[:1], r.group.BaseSHA, mergebot.StagingUnknown, nil)
	r.g.everyRun(redStagingJobs())
	r.step(t)
	all := r.all(t)
	alone := all[len(all)-1]
	if len(all) != 3 || !slices.Equal(stagingNumbers(alone.Members), []int{1}) || alone.HalfOf != uuid.Nil {
		t.Fatalf("stagings = %+v; want #1 alone outside the split's half; %s", all, r.logs.String())
	}
	if consumed := consumedHalves(t, r, split.ID); len(consumed) != 0 {
		t.Fatalf("split %s consumed halves %v; want both pending after #1 ran alone", split.ID, consumed)
	}
	requireFailedAloneStaging(t, r, 3)
	r.step(t)
	all = r.all(t)
	if half := all[len(all)-1]; len(all) != 4 || half.HalfOf != split.ID || !slices.Equal(stagingNumbers(half.Members), []int{2}) {
		t.Fatalf("stagings = %+v; want the rest of the first half next; %s", all, r.logs.String())
	}
}

// The same holds where the unit lies beyond the latest group's size, so the bot reads its head
// again and selects a second time from the members the first selection kept. The second selection
// sees the unit alone and cannot see that it cut the half; the first one's answer stands.
func TestStagingARunAloneBeyondTheGroupsSizeLeavesItsHalfPending(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	split := seedStagingSplit(t, r, [][]int{{1, 2}, {3, 4}})
	r.group.Members = r.group.Members[1:]
	r.group.LeftOut = []mergebot.LeftOut{{Number: 1, Head: "head-1", Reason: mergebot.LeftOutBeyondSize}}
	r.recordGroup(t)
	r.g.pull[1] = mergebot.PullRequestState{Head: "head-1"}
	seedSelectionEnding(t, r, []mergebot.Member{{Number: 1, Head: "head-1"}}, r.group.BaseSHA, mergebot.StagingUnknown, nil)
	r.g.everyRun(redStagingJobs())
	r.step(t)
	all := r.all(t)
	alone := all[len(all)-1]
	if len(all) != 3 || !slices.Equal(stagingNumbers(alone.Members), []int{1}) || alone.HalfOf != uuid.Nil {
		t.Fatalf("stagings = %+v; want #1 alone outside the split's half; %s", all, r.logs.String())
	}
	if consumed := consumedHalves(t, r, split.ID); len(consumed) != 0 {
		t.Fatalf("split %s consumed halves %v; want both pending after #1 ran alone", split.ID, consumed)
	}
	requireFailedAloneStaging(t, r, 3)
	r.step(t)
	all = r.all(t)
	if half := all[len(all)-1]; len(all) != 4 || half.HalfOf != split.ID || !slices.Equal(stagingNumbers(half.Members), []int{2}) {
		t.Fatalf("stagings = %+v; want the rest of the first half next; %s", all, r.logs.String())
	}
}

// In stage mode a unit whose run alone passes does not merge, and the pass ends its hold: the
// split's halves then start in board order, the unit back in its half. A hold that still counts
// the unknown ending before the pass shrinks every selection to the unit again, which the bot
// does not run twice at one base, so no half starts.
func TestStagingAPassingRunAloneFreesItsUnitForTheLaterHalves(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	split := seedStagingSplit(t, r, [][]int{{1, 2}, {3, 4}})
	seedSelectionEnding(t, r, r.group.Members[:1], r.group.BaseSHA, mergebot.StagingUnknown, nil)
	r.g.everyRun(greenStagingJobs())
	r.step(t)
	all := r.all(t)
	if alone := all[len(all)-1]; len(all) != 3 || !slices.Equal(stagingNumbers(alone.Members), []int{1}) || alone.Verdict != mergebot.StagingPassed {
		t.Fatalf("stagings = %+v; want #1 to pass alone first; %s", all, r.logs.String())
	}
	for _, want := range [][]int{{1, 2}, {3, 4}} {
		r.step(t)
		all = r.all(t)
		if half := all[len(all)-1]; half.HalfOf != split.ID || !slices.Equal(stagingNumbers(half.Members), want) {
			t.Fatalf("stagings = %+v; want the half %v next; %s", all, want, r.logs.String())
		}
	}
}

func TestStagingStoredHoldConsumesAHalfEvenWithoutFallbackCI(t *testing.T) {
	t.Parallel()
	for _, emptyFallback := range []bool{false, true} {
		t.Run(map[bool]string{false: "fallback_already_tested", true: "fallback_empty"}[emptyFallback], func(t *testing.T) {
			r := newStagingRig(t)
			r.group.Members = []mergebot.Member{{Number: 1, Head: "head-1"}, {Number: 7, Head: "head-7"}, {Number: 8, Head: "head-8"}, {Number: 9, Head: "head-9"}}
			r.group.LeftOut = []mergebot.LeftOut{{Number: 10, Reason: mergebot.LeftOutBeyondSize}}
			r.recordGroup(t)
			old := seedSelectionEnding(t, r, []mergebot.Member{{Number: 1, Head: "head-1"}, {Number: 2, Head: "head-2"}}, "old-source", mergebot.StagingSplits, [][]int{{1}, {2}})
			seedSelectionEnding(t, r, []mergebot.Member{{Number: 10, Head: "head-10"}, {Number: 11, Head: "head-11"}}, "newer-source", mergebot.StagingSplits, [][]int{{10}, {11}})
			seedSelectionEnding(t, r, r.group.Members[1:], r.group.BaseSHA, mergebot.StagingPassed, nil)
			seedFailedAlone(t, r, r.group.Members[0], r.group.BaseSHA)
			if emptyFallback {
				for _, m := range r.group.Members[1:] {
					seedFailedAlone(t, r, m, r.group.BaseSHA)
				}
			}
			r.g.pull[10] = mergebot.PullRequestState{Head: "head-10"}
			var before int
			if err := r.p.QueryRow(t.Context(), `select count(*) from merge_bot_stagings`).Scan(&before); err != nil {
				t.Fatal(err)
			}
			r.step(t)
			var after int
			if err := r.p.QueryRow(t.Context(), `select count(*) from merge_bot_stagings`).Scan(&after); err != nil {
				t.Fatal(err)
			}
			last := stagingForTimeout(t, r)
			if after != before+1 || len(last.Members) != 1 || last.Members[0].Number != 10 || len(r.builder.sent) != 1 {
				t.Fatalf("stored hold blocked the newer half or started fallback CI: %+v, before=%d after=%d pushes=%d; %s", last, before, after, len(r.builder.sent), r.logs.String())
			}
			var consumed []int
			if err := r.p.QueryRow(t.Context(), `select consumed_halves from merge_bot_stagings where id=$1`, old.ID).Scan(&consumed); err != nil || len(consumed) != 1 || consumed[0] != 1 {
				t.Fatalf("the impossible half was not retired without fallback: %v %v", consumed, err)
			}
		})
	}
}

func TestStagingHalfRetirementsRespectTheStepBoundAndResume(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.group.Members = []mergebot.Member{{Number: 1, Head: "head-1"}, {Number: 7, Head: "head-7"}, {Number: 8, Head: "head-8"}, {Number: 9, Head: "head-9"}}
	r.group.LeftOut = []mergebot.LeftOut{{Number: 10, Reason: mergebot.LeftOutBeyondSize}}
	r.recordGroup(t)
	for n := range 9 {
		seedSelectionEnding(t, r, []mergebot.Member{{Number: 1, Head: "head-1"}, {Number: 2, Head: "head-2"}}, string(rune('a'+n)), mergebot.StagingSplits, [][]int{{1}, {2}})
	}
	newer := seedSelectionEnding(t, r, []mergebot.Member{{Number: 10, Head: "head-10"}, {Number: 11, Head: "head-11"}}, "newer", mergebot.StagingSplits, [][]int{{10}, {11}})
	seedFailedAlone(t, r, r.group.Members[0], r.group.BaseSHA)
	if _, _, _, err := r.s.NextHalf(t.Context(), stagingRepo, nil); err != mergebot.ErrStagingHalfSelectionBudget {
		t.Fatalf("retirements exceeded their per-step bound: %v", err)
	}
	var consumed int
	if err := r.p.QueryRow(t.Context(), `select count(*) from merge_bot_stagings where 1=any(consumed_halves)`).Scan(&consumed); err != nil || consumed < 1 || consumed > mergebot.StagingTransitionsPerStep {
		t.Fatalf("retirement writes = %d %v", consumed, err)
	}
	for range 8 {
		split, half, ok, err := r.s.NextHalf(t.Context(), stagingRepo, nil)
		if err == mergebot.ErrStagingHalfSelectionBudget {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if ok && split.ID == newer.ID && len(half) == 1 && half[0] == 10 {
			return
		}
	}
	t.Fatal("bounded paginated selection did not resume past retained/retired work")
}
