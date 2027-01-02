package mergebot_test

import (
	"cmp"
	"context"
	"slices"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
)

type reuseOwnCIReads struct {
	mu      sync.Mutex
	numbers []int
	heads   []string
	bases   []string
	state   map[int]mergebot.OwnCIState
}

func (g *reuseOwnCIReads) read(_ context.Context, _ string, number int, head, base string) mergebot.OwnCI {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.numbers = append(g.numbers, number)
	g.heads = append(g.heads, head)
	g.bases = append(g.bases, base)
	return mergebot.OwnCI{State: cmp.Or(g.state[number], mergebot.OwnCIPassed), Run: 41}
}

func (g *reuseOwnCIReads) readNumbers() []int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.numbers)
}

type reuseStartStore struct {
	*mergebotstore.Store
	reads   *reuseOwnCIReads
	atStart [][]int
}

func (s *reuseStartStore) StartStaging(ctx context.Context, st mergebot.Staging, drops []mergebot.StagingDrop) (bool, error) {
	s.atStart = append(s.atStart, s.reads.readNumbers())
	return s.Store.StartStaging(ctx, st, drops)
}

const reuseOwnCIBase = "trunk-of-the-pass"

func reuseStartRig(t *testing.T) (*stagingRig, *reuseOwnCIReads, *reuseStartStore) {
	t.Helper()
	r := newStagingRig(t)
	r.g.noRuns = true
	reads := &reuseOwnCIReads{state: map[int]mergebot.OwnCIState{}}
	starts := &reuseStartStore{Store: r.s, reads: reads}
	r.b.OwnCI, r.b.Stagings = reads.read, starts
	return r, reads, starts
}

func reusedFacts(r *stagingRig) []mergebot.ReusedOwnCI {
	facts := make([]mergebot.ReusedOwnCI, len(r.group.Members))
	for k, m := range r.group.Members {
		facts[k] = mergebot.ReusedOwnCI{Number: m.Number, Head: m.Head, Base: reuseOwnCIBase, State: mergebot.OwnCIPassed}
	}
	return facts
}

func markReused(t *testing.T, r *stagingRig, facts []mergebot.ReusedOwnCI) mergebot.Group {
	t.Helper()
	g := r.nextGroup(t)
	facts = slices.Clone(facts)
	for k := range facts {
		facts[k].Judgement = g.Judgement
	}
	g.OwnCIReused = facts
	if inserted, err := r.s.RecordGroup(t.Context(), g); err != nil || inserted {
		t.Fatalf("record the same group with reused own ci = %v, %v; want no new record", inserted, err)
	}
	last := lastGroup(t, r)
	if !slices.Equal(last.OwnCIReused, facts) || last.OwnCIRefused {
		t.Fatalf("the last group marks %+v (refused %t), want %+v", last.OwnCIReused, last.OwnCIRefused, facts)
	}
	return last
}

func lastGroup(t *testing.T, r *stagingRig) mergebot.Group {
	t.Helper()
	last, found, err := r.s.LastGroup(t.Context(), stagingRepo)
	if err != nil || !found {
		t.Fatalf("the last group: %v, %v", found, err)
	}
	return last
}

// A staging of a group whose own-ci facts came from its judged pass's read (Group.OwnCIReused)
// starts only after the bot reads each of them from GitHub again, at their heads and bases, and
// gets the same states; it then clears the mark, so a later start reads none. Where a read gives
// another state, the bot stops reading, starts no staging, and marks the group refused: later
// steps read nothing and start nothing until a judged pass records the group again. A group with no
// reused fact starts with no read.
func TestMergeBotStartsAStagingOfReusedOwnCIOnlyWhereGitHubReadsTheSame(t *testing.T) {
	t.Parallel()
	t.Run("the reads give the same states", func(t *testing.T) {
		t.Parallel()
		r, reads, starts := reuseStartRig(t)
		markReused(t, r, reusedFacts(r))
		r.step(t)
		if want := [][]int{{1, 2, 3, 4}}; !slices.EqualFunc(starts.atStart, want, slices.Equal[[]int]) {
			t.Fatalf("own ci reads before each start = %v, want %v; %s", starts.atStart, want, r.logs.String())
		}
		if got := reads.bases[:4]; !slices.Equal(got, []string{reuseOwnCIBase, reuseOwnCIBase, reuseOwnCIBase, reuseOwnCIBase}) {
			t.Errorf("the reads asked for the bases %v, want the bases the pass read", got)
		}
		if got := reads.heads[:4]; !slices.Equal(got, []string{"head-1", "head-2", "head-3", "head-4"}) {
			t.Errorf("the reads asked for the heads %v, want the heads the pass read", got)
		}
		if last := lastGroup(t, r); len(last.OwnCIReused) != 0 || last.OwnCIRefused {
			t.Errorf("after the start the group marks %+v (refused %t), want none", last.OwnCIReused, last.OwnCIRefused)
		}
		if all := r.all(t); len(all) != 1 || len(all[0].Members) != 4 {
			t.Errorf("stagings = %+v, want one of the four members", all)
		}
	})
	t.Run("a read gives another state", func(t *testing.T) {
		t.Parallel()
		r, reads, starts := reuseStartRig(t)
		facts := markReused(t, r, reusedFacts(r)).OwnCIReused
		reads.state[2] = mergebot.OwnCINotPassed
		r.step(t)
		if got := reads.readNumbers(); !slices.Equal(got, []int{1, 2}) {
			t.Errorf("own ci reads = %v, want #1 and #2, stopping at the state that differs", got)
		}
		if len(starts.atStart) != 0 || len(r.all(t)) != 0 {
			t.Fatalf("a staging started from a group whose own ci read differs: %v, %+v", starts.atStart, r.all(t))
		}
		if last := lastGroup(t, r); !last.OwnCIRefused || !slices.Equal(last.OwnCIReused, facts) {
			t.Fatalf("the group marks %+v (refused %t), want its facts refused", last.OwnCIReused, last.OwnCIRefused)
		}
		r.step(t)
		if got := reads.readNumbers(); !slices.Equal(got, []int{1, 2}) || len(r.all(t)) != 0 {
			t.Fatalf("a later step read %v and staged %+v, want no read and no staging", got, r.all(t))
		}
		delete(reads.state, 2)
		markReused(t, r, facts)
		r.step(t)
		if want := [][]int{{1, 2, 1, 2, 3, 4}}; !slices.EqualFunc(starts.atStart, want, slices.Equal[[]int]) {
			t.Fatalf("after a judged pass records the group again, own ci reads before each start = %v, want %v; %s", starts.atStart, want, r.logs.String())
		}
	})
	t.Run("no fact was reused", func(t *testing.T) {
		t.Parallel()
		r, _, starts := reuseStartRig(t)
		r.step(t)
		if want := [][]int{nil}; !slices.EqualFunc(starts.atStart, want, slices.Equal[[]int]) {
			t.Fatalf("own ci reads before each start = %v, want one start with none; %s", starts.atStart, r.logs.String())
		}
	})
}

// The store keeps a group's reused own-ci facts on its member and left-out rows, in row order, and
// settles them only where they are still the ones the bot checked: a settle of other facts, of the
// same facts with another state, or of the same states from an older judged pass changes nothing.
// A refusal keeps the facts and marks the group refused, a second settle of a refused group
// changes nothing, a judged pass that records the same group again replaces them and lifts the
// refusal, and a settle that agrees clears them.
func TestMergeBotStoreSettlesReusedOwnCIOnlyWhereItIsStillTheOneChecked(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	ctx := t.Context()
	r.group.Members = r.group.Members[:2]
	r.group.LeftOut = []mergebot.LeftOut{{Number: 3, Head: "head-3", Reason: mergebot.LeftOutCheckNotPassed, Check: mergebot.CICheck}}
	g := r.nextGroup(t)
	facts := []mergebot.ReusedOwnCI{
		{Number: 2, Head: "head-2", Base: reuseOwnCIBase, State: mergebot.OwnCIStoppedAtLimit, Judgement: g.Judgement},
		{Number: 3, Head: "head-3", Base: reuseOwnCIBase, State: mergebot.OwnCINotPassed, Judgement: g.Judgement},
	}
	g.OwnCIReused = facts
	if inserted, err := r.s.RecordGroup(ctx, g); err != nil || !inserted {
		t.Fatalf("record a group with reused own ci = %v, %v", inserted, err)
	}
	last := lastGroup(t, r)
	if !slices.Equal(last.OwnCIReused, facts) || last.OwnCIRefused {
		t.Fatalf("the recorded group marks %+v (refused %t), want %+v", last.OwnCIReused, last.OwnCIRefused, facts)
	}
	settle := func(checked []mergebot.ReusedOwnCI, refused bool) bool {
		t.Helper()
		settled, err := r.s.SettleOwnCIReuse(ctx, stagingRepo, last.ID, checked, refused)
		if err != nil {
			t.Fatal(err)
		}
		return settled
	}
	otherState := slices.Clone(facts)
	otherState[1].State = mergebot.OwnCIPassed
	if settle(facts[:1], true) || settle(otherState, true) {
		t.Fatal("a settle of facts the group does not hold settled the group")
	}
	if !settle(facts, true) {
		t.Fatal("a refusal of the facts the group holds did not settle")
	}
	if got := lastGroup(t, r); !got.OwnCIRefused || !slices.Equal(got.OwnCIReused, facts) {
		t.Fatalf("a refused group marks %+v (refused %t), want its facts refused", got.OwnCIReused, got.OwnCIRefused)
	}
	if settle(facts, false) {
		t.Fatal("a settle of a refused group settled it")
	}
	again := markReused(t, r, facts).OwnCIReused
	if again[0].Judgement <= facts[0].Judgement {
		t.Fatalf("the later pass's facts carry judgement %d, want one after %d", again[0].Judgement, facts[0].Judgement)
	}
	if settle(facts, false) {
		t.Fatal("a settle of the same states from an older judged pass settled the group")
	}
	if !settle(again, false) {
		t.Fatal("a settle that agrees with the facts the group holds did not settle")
	}
	if got := lastGroup(t, r); len(got.OwnCIReused) != 0 || got.OwnCIRefused || got.ID != last.ID {
		t.Fatalf("a settled group %s marks %+v (refused %t), want group %s with none", got.ID, got.OwnCIReused, got.OwnCIRefused, last.ID)
	}
	if settled, err := r.s.SettleOwnCIReuse(ctx, stagingRepo, uuid.Must(uuid.NewV7()), nil, false); err != nil || settled {
		t.Fatalf("a settle of no group = %v, %v", settled, err)
	}
}
