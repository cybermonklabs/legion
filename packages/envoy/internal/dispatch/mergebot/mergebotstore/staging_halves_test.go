package mergebotstore_test

import (
	"maps"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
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
	if changed, err := s.ConsumeStagingHalf(t.Context(), g.Repo, parent.ID, []int{7, 8}, nil, g.ID); err != nil || changed {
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
	for _, row := range []struct {
		name  string
		group uuid.UUID
		want  bool
	}{
		{"a group that is not the latest", newID(t), false},
		{"the latest group", g.ID, true},
		{"the latest group, the half consumed", g.ID, false},
	} {
		if changed, err := s.ConsumeStagingHalf(t.Context(), g.Repo, parent.ID, []int{9}, nil, row.group); err != nil || changed != row.want {
			t.Fatalf("half CAS read on %s = %v %v; want %v", row.name, changed, err, row.want)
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

// A group recorded while a half is consumed on the group before it waits for the consumption to
// commit: the consumption holds the judgement mark that recording a group locks. So a half is
// never consumed on a group that a newer group replaced before the consumption committed.
func TestAHalfIsNotConsumedOnAGroupThatANewerGroupReplacedMeanwhile(t *testing.T) {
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
	held, err := p.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Rollback(t.Context()) }()
	if _, err := held.Exec(t.Context(), `select from merge_bot_stagings where repo=$1 and id=$2 for update`, g.Repo, parent.ID); err != nil {
		t.Fatal(err)
	}
	type result struct {
		ok  bool
		err error
	}
	consumed, recorded := make(chan result, 1), make(chan result, 1)
	go func() {
		ok, err := s.ConsumeStagingHalf(t.Context(), g.Repo, parent.ID, []int{9}, nil, g.ID)
		consumed <- result{ok, err}
	}()
	waiting := func() int {
		var n int
		if err := p.QueryRow(t.Context(), lockwaittest.CountWaiting).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	testwait.Until(t, "the consumption waiting on the split's row", func() (int, bool) { n := waiting(); return n, n == 1 })
	newer := g
	newer.ID = newID(t)
	newer.Judgement = g.Judgement + 1
	newer.PassAt = day.Add(time.Hour)
	newer.BaseSHA = "newer"
	go func() {
		ok, err := s.RecordGroup(t.Context(), newer)
		recorded <- result{ok, err}
	}()
	var early *result
	testwait.Until(t, "the newer group recorded, or waiting on the consumption", func() (int, bool) {
		select {
		case r := <-recorded:
			early = &r
			return 0, true
		default:
		}
		n := waiting()
		return n, n == 2
	})
	if err := held.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	c := testwait.Receive(t, "the consumption", consumed)
	r := early
	if r == nil {
		later := testwait.Receive(t, "the newer group", recorded)
		r = &later
	}
	if c.err != nil || r.err != nil || !r.ok {
		t.Fatalf("consumption = %v %v, newer group recorded = %v %v", c.ok, c.err, r.ok, r.err)
	}
	if early != nil && c.ok {
		t.Fatalf("the half was consumed on group %s after group %s was recorded", g.ID, newer.ID)
	}
}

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

// A split stands for its members at its base, so the same members are not staged there again,
// until a later staging of one of them ends with no result, as a half does after three cancels.
// Then the split is no result for them, and the members are staged again at the same base.
func TestASplitIsNoResultOnceALaterStagingOfItsMembersEndedWithoutOne(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		later func(g mergebot.Group, split uuid.UUID) mergebot.Staging
		again bool
	}{
		{"control: nothing ended after the split", nil, false},
		{"control: a staging of another pull request ended after three cancels", func(g mergebot.Group, _ uuid.UUID) mergebot.Staging {
			return mergebot.Staging{Repo: g.Repo, ID: newID(t), Group: g.ID, BaseSHA: g.BaseSHA, Members: []mergebot.Member{{Number: 99, Head: "head-99"}}}
		}, false},
		{"a half ended after three cancels", func(g mergebot.Group, split uuid.UUID) mergebot.Staging {
			return mergebot.Staging{Repo: g.Repo, ID: newID(t), Group: g.ID, HalfOf: split, BaseSHA: g.BaseSHA, Members: g.Members[:2]}
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, p := openStore(t)
			g := group(t, p, "acme/widgets", day)
			record(t, s, g)
			split := mergebot.Staging{Repo: g.Repo, ID: newID(t), Group: g.ID, BaseSHA: g.BaseSHA, Members: g.Members}
			if ok, err := s.StartStaging(t.Context(), split, nil); err != nil || !ok {
				t.Fatal(ok, err)
			}
			if ok, err := s.EndStaging(t.Context(), g.Repo, split.ID, 0, 0, mergebot.StagingSplits, nil, [][]int{{7, 8}, {9}}, mergebot.ModeStage); err != nil || !ok {
				t.Fatal(ok, err)
			}
			if tc.later != nil {
				later := tc.later(g, split.ID)
				if ok, err := s.StartStaging(t.Context(), later, nil); err != nil || !ok {
					t.Fatalf("control: the later staging did not start: %v %v", ok, err)
				}
				if ok, err := s.EndStaging(t.Context(), g.Repo, later.ID, 0, 0, mergebot.StagingCancelledThrice, nil, nil, mergebot.ModeStage); err != nil || !ok {
					t.Fatal(ok, err)
				}
			}
			if _, err := p.Exec(t.Context(), `update merge_bot_stagings set ended_at=ended_at-interval '1 hour' where repo=$1`, g.Repo); err != nil {
				t.Fatal(err)
			}
			last, found, err := s.LastAuthoritativeStaging(t.Context(), g.Repo)
			if err != nil {
				t.Fatal(err)
			}
			if stands := found && last.ID == split.ID; stands == tc.again {
				t.Errorf("the split is the last staging with a result: %t; want %t", stands, !tc.again)
			}
			again := mergebot.Staging{Repo: g.Repo, ID: newID(t), Group: g.ID, BaseSHA: g.BaseSHA, Members: g.Members}
			if ok, err := s.StartStaging(t.Context(), again, nil); err != nil || ok != tc.again {
				t.Errorf("staging the split's members again at its base = %v, %v; want %v", ok, err, tc.again)
			}
		})
	}
}
