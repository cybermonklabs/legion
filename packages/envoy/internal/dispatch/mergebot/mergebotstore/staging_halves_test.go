package mergebotstore_test

import (
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func TestStagingHalfConsumptionIsAtomicAndNeverReadAgain(t *testing.T) {
	t.Parallel()
	s, p := openStore(t)
	g := group(t, p, "acme/widgets", day)
	record(t, s, g)
	parent := mergebot.Staging{Repo: g.Repo, ID: newID(t), Group: g.ID, BaseSHA: g.BaseSHA, Members: g.Members}
	if ok, err := s.StartStaging(t.Context(), parent); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if ok, err := s.EndStaging(t.Context(), g.Repo, parent.ID, 0, 0, mergebot.StagingSplits, nil, [][]int{{7, 8}, {9}}, mergebot.ModeLand); err != nil || !ok {
		t.Fatal(ok, err)
	}
	child := mergebot.Staging{Repo: g.Repo, ID: newID(t), Group: g.ID, HalfOf: parent.ID, BaseSHA: g.BaseSHA, Members: g.Members[:2]}
	if ok, err := s.StartStaging(t.Context(), child); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if ok, err := s.EndStaging(t.Context(), g.Repo, child.ID, 0, 0, mergebot.StagingPassed, nil, nil, mergebot.ModeLand); err != nil || !ok {
		t.Fatal(ok, err)
	}
	// A passed land staging stays in flight until its group lands; this child has landed.
	if _, err := p.Exec(t.Context(), `update merge_bot_stagings set ended_at=tested_at where id=$1`, child.ID); err != nil {
		t.Fatal(err)
	}
	if changed, err := s.ConsumeStagingHalf(t.Context(), g.Repo, parent.ID, []int{7, 8}); err != nil || changed {
		t.Fatalf("staged half was consumed twice: %v %v", changed, err)
	}
	bad := child
	bad.ID = newID(t)
	bad.Members = []mergebot.Member{{Number: 99, Head: "not-a-source-head"}}
	if ok, err := s.StartStaging(t.Context(), bad); err == nil || ok {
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
		if changed, err := s.ConsumeStagingHalf(t.Context(), g.Repo, parent.ID, []int{9}); err != nil || changed != want {
			t.Fatalf("half CAS = %v %v; want %v", changed, err, want)
		}
	}
	stale := child
	stale.ID = newID(t)
	stale.Members = g.Members[2:]
	if ok, err := s.StartStaging(t.Context(), stale); err != nil || ok {
		t.Fatalf("a retired half started again: %v %v", ok, err)
	}
	if split, half, ok, err := s.NextHalf(t.Context(), g.Repo, nil); err != nil || ok {
		t.Fatalf("consumed/staged half was read again: %s %v %v %v", split.ID, half, ok, err)
	}
}
