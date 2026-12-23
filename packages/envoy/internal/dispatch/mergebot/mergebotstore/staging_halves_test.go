package mergebotstore_test

import (
	"maps"
	"reflect"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func TestStagingHalfConsumptionIsAtomicAndNeverReadAgain(t *testing.T) {
	t.Parallel()
	s, p := openStore(t)
	g := group(t, p, "acme/widgets", day)
	record(t, s, g)
	parent := mergebot.Staging{Repo: g.Repo, ID: newID(t), Group: g.ID, BaseSHA: g.BaseSHA, Members: g.Members}
	if ok, err := s.StartStaging(t.Context(), parent, nil); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if ok, err := s.EndStaging(t.Context(), g.Repo, parent.ID, 0, 0, mergebot.StagingSplits, nil, [][]int{{7, 8}, {9}}, mergebot.ModeLand); err != nil || !ok {
		t.Fatal(ok, err)
	}
	child := mergebot.Staging{Repo: g.Repo, ID: newID(t), Group: g.ID, HalfOf: parent.ID, BaseSHA: g.BaseSHA, Members: g.Members[:2]}
	if ok, err := s.StartStaging(t.Context(), child, nil); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if ok, err := s.EndStaging(t.Context(), g.Repo, child.ID, 0, 0, mergebot.StagingPassed, nil, nil, mergebot.ModeLand); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if _, err := p.Exec(t.Context(), `update merge_bot_stagings set ended_at=tested_at where id=$1`, child.ID); err != nil {
		t.Fatal(err)
	}
	if changed, err := s.ConsumeStagingHalf(t.Context(), g.Repo, parent.ID, []int{7, 8}, nil); err != nil || changed {
		t.Fatalf("staged half was consumed twice: %v %v", changed, err)
	}
	bad := child
	bad.ID = newID(t)
	bad.Members = []mergebot.Member{{Number: 99, Head: "not-a-source-head"}}
	if ok, err := s.StartStaging(t.Context(), bad, nil); err == nil || ok {
		t.Fatalf("invalid half start = %v %v", ok, err)
	}
	var consumed []int
	var badExists bool
	if err := p.QueryRow(t.Context(), `select consumed_halves from merge_bot_stagings where id=$1`, parent.ID).Scan(&consumed); err != nil || !reflect.DeepEqual(consumed, []int{1}) {
		t.Fatalf("failed start changed consumption: %v %v", consumed, err)
	}
	if err := p.QueryRow(t.Context(), `select exists(select 1 from merge_bot_stagings where id=$1)`, bad.ID).Scan(&badExists); err != nil || badExists {
		t.Fatalf("failed half claim left a staging: %v %v", badExists, err)
	}
	for _, want := range []bool{true, false} {
		if changed, err := s.ConsumeStagingHalf(t.Context(), g.Repo, parent.ID, []int{9}, nil); err != nil || changed != want {
			t.Fatalf("half CAS = %v %v; want %v", changed, err, want)
		}
	}
	stale := child
	stale.ID = newID(t)
	stale.Members = g.Members[2:]
	if ok, err := s.StartStaging(t.Context(), stale, nil); err != nil || ok {
		t.Fatalf("a retired half started again: %v %v", ok, err)
	}
	if split, half, ok, err := s.NextHalf(t.Context(), g.Repo, nil); err != nil || ok {
		t.Fatalf("consumed/staged half was read again: %s %v %v %v", split.ID, half, ok, err)
	}
}

// SettleStageEraHalves consumes, with the reason stage_era, each half not consumed yet of every
// ended split of the repository that land did not start: one stage started, and one from before
// the start mode was recorded. A split land started keeps its halves pending, and so does another
// repository's split. A second settlement changes nothing.
func TestSettleStageEraHalvesConsumesOnlyHalvesOfSplitsLandDidNotStart(t *testing.T) {
	t.Parallel()
	s, p := openStore(t)
	g := group(t, p, "acme/widgets", day)
	record(t, s, g)
	split := func(repo, mode, base string, consumed ...int) uuid.UUID {
		t.Helper()
		st := mergebot.Staging{Repo: repo, ID: newID(t), Group: g.ID, BaseSHA: base, Members: g.Members, StartedMode: mode}
		if ok, err := s.StartStaging(t.Context(), st, nil); err != nil || !ok {
			t.Fatal(ok, err)
		}
		if ok, err := s.EndStaging(t.Context(), repo, st.ID, 0, 0, mergebot.StagingSplits, nil, [][]int{{7, 8}, {9}}, mergebot.ModeStage); err != nil || !ok {
			t.Fatal(ok, err)
		}
		if _, err := p.Exec(t.Context(), `update merge_bot_stagings set consumed_halves=$2 where id=$1`, st.ID, append([]int{}, consumed...)); err != nil {
			t.Fatal(err)
		}
		return st.ID
	}
	land := split(g.Repo, mergebot.ModeLand, "land-base")
	stage := split(g.Repo, mergebot.ModeStage, "stage-base")
	unrecorded := split(g.Repo, "", "unrecorded-base")
	partly := split(g.Repo, mergebot.ModeStage, "partly-base", 1)
	other := split("acme/other", mergebot.ModeStage, "other-base")
	stageEra := map[string]string{"1": "stage_era", "2": "stage_era"}
	want := map[uuid.UUID]struct {
		consumed []int
		reasons  map[string]string
	}{
		land:       {[]int{}, map[string]string{}},
		stage:      {[]int{1, 2}, stageEra},
		unrecorded: {[]int{1, 2}, stageEra},
		partly:     {[]int{1, 2}, map[string]string{"2": "stage_era"}},
		other:      {[]int{}, map[string]string{}},
	}
	for range 2 {
		if err := s.SettleStageEraHalves(t.Context(), g.Repo); err != nil {
			t.Fatal(err)
		}
		for id, w := range want {
			var consumed []int
			var reasons map[string]string
			if err := p.QueryRow(t.Context(), `select consumed_halves,consumed_half_reasons from merge_bot_stagings where id=$1`, id).Scan(&consumed, &reasons); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(consumed, w.consumed) || !maps.Equal(reasons, w.reasons) {
				t.Fatalf("split %s reads consumed %v with reasons %v; want %v with %v", id, consumed, reasons, w.consumed, w.reasons)
			}
		}
	}
	if next, half, ok, err := s.NextHalf(t.Context(), g.Repo, nil); err != nil || !ok || next.ID != land || !slices.Equal(half, []int{7, 8}) {
		t.Fatalf("next half = %s %v %t %v; want the first half of the split land started", next.ID, half, ok, err)
	}
}
