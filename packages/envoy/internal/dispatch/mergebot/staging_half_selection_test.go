package mergebot_test

import (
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

func seedSelectionEnding(t *testing.T, r *stagingRig, members []mergebot.Member, base string, verdict mergebot.StagingVerdict, halves [][]int) mergebot.Staging {
	t.Helper()
	s := mergebot.Staging{Repo: stagingRepo, ID: uuid.Must(uuid.NewV7()), Group: r.group.ID, BaseSHA: base, Members: members}
	if ok, err := r.s.StartStaging(t.Context(), s, nil); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if verdict == mergebot.StagingUnknown {
		if ok, err := r.s.EndUnknownStaging(t.Context(), stagingRepo, s.ID, 0, 0, "selection fixture: unknown cause", mergebot.ModeLand, nil); err != nil || !ok {
			t.Fatal(ok, err)
		}
	} else {
		if ok, err := r.s.EndStaging(t.Context(), stagingRepo, s.ID, 0, 0, verdict, nil, halves, mergebot.ModeLand); err != nil || !ok {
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

// seedFailedAlone ends a staging of m alone on base with m leaving as failed alone, which holds
// m's head out of later groups.
func seedFailedAlone(t *testing.T, r *stagingRig, m mergebot.Member, base string) {
	t.Helper()
	s := mergebot.Staging{Repo: stagingRepo, ID: uuid.Must(uuid.NewV7()), Group: r.group.ID, BaseSHA: base, Members: []mergebot.Member{m}}
	if ok, err := r.s.StartStaging(t.Context(), s, nil); err != nil || !ok {
		t.Fatal(ok, err)
	}
	left := []mergebot.StagingLeft{{Repo: stagingRepo, Staging: s.ID, Number: m.Number, Head: m.Head, Reason: mergebot.LeftFailedAlone}}
	if ok, err := r.s.EndStaging(t.Context(), stagingRepo, s.ID, 0, 0, mergebot.StagingLeaves, left, nil, mergebot.ModeLand); err != nil || !ok {
		t.Fatal(ok, err)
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
