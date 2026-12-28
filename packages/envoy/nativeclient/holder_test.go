package nativeclient

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type nobody struct{}

func (nobody) Give(context.Context, Item, func(Answer) uint64) error { return nil }
func (nobody) Tell(Word)                                             {}

func loneHolder() *holder {
	return newHolder(&Session{
		clock: clock.Real(), times: DefaultTimes(), log: slog.New(slog.DiscardHandler), cfg: Config{Host: nobody{}},
	}, Role{Project: "ACME", Name: "reviewer"})
}

func TestAReleaseWaitsForAnAnswerThatIsNotTakenIn(t *testing.T) {
	t.Parallel()
	h, now := loneHolder(), time.Now()
	h.held, h.epoch = true, 7
	h.row.flow()
	h.row.add(nil, []*entry{{id: "one", order: 2, item: Item{Copy: &Copy{ID: "one"}}}}, false)
	_, started, given, _ := h.row.next()
	h.release(7, now.Add(time.Minute))
	h.takeAnswers(now)
	h.row.answer(started, given, Handled)
	if c := h.nextAsk(now); c != nil {
		t.Errorf("a %s goes out before the receipt of what the host has just handled", c.verb)
	}
	h.takeAnswers(now)
	if len(h.ends) != 1 {
		t.Fatalf("%d receipts are owed, want one", len(h.ends))
	}
	clear(h.ends)
	if c := h.nextAsk(now); c == nil || c.verb != native.RoleCallVerbRelease {
		t.Errorf("with nothing owed the next call is %+v, want the release", c)
	}
}

func TestPausesThatAreOverAreForgotten(t *testing.T) {
	t.Parallel()
	h, now := loneHolder(), time.Now()
	for i := range 1000 {
		at := now.Add(time.Duration(i) * time.Second)
		h.pause(&call{key: fmt.Sprint("receipt ", i)}, at.Add(3*time.Second), at)
	}
	if n := len(h.pauses); n > 4 {
		t.Errorf("%d pauses are kept, want those that still run", n)
	}
}

func TestALookReleasesALeaseThatTheHostDoesNotWant(t *testing.T) {
	t.Parallel()
	own, err := native.EncodeRoleLeaseRead(native.RoleLeaseRead{
		Result: native.LeaseResultLease, HolderEpoch: 7,
		Holder: &native.RoleLeaseHolder{Session: "s", ClientInstanceID: "p", HolderState: "live"},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, wanted := range []bool{true, false} {
		v, err := afterRead(own, standing{session: "s", instance: "p", held: true, epoch: 7, wanted: wanted})
		if err != nil || (v.do == giveUp) == wanted {
			t.Errorf("a look shows the lease that the session holds, and the host wants the role: %t. The library does %v, %v", wanted, v.do, err)
		}
	}
}

func TestTheAnswerToAnOldReleaseLeavesTheNewOne(t *testing.T) {
	t.Parallel()
	h, now := loneHolder(), time.Now()
	h.held, h.epoch = true, 7
	h.release(7, now)
	old := h.nextAsk(now)
	h.asking = old
	h.giveUp(8, now)
	old.react(verdict{do: settled})
	if h.releasing != 8 || !h.held || h.epoch != 8 {
		t.Errorf("after the answer for epoch 7 the release of epoch %d is owed, and the role is held %t under epoch %d, want both for 8", h.releasing, h.held, h.epoch)
	}
}

func TestAnAnswerThatIsNotTakenInHasItsTimeOnANewConnection(t *testing.T) {
	t.Parallel()
	h, now := loneHolder(), time.Now()
	h.held, h.epoch = true, 7
	h.row.flow()
	h.row.add(nil, []*entry{{id: "one", order: 2, item: Item{Copy: &Copy{ID: "one"}}}}, false)
	_, started, given, _ := h.row.next()
	h.release(7, now.Add(-time.Minute))
	h.row.answer(started, given, Handled)
	h.connected(&link{}, false)
	if c := h.nextAsk(time.Now()); c != nil {
		t.Errorf("a %s goes out beside the receipt of what the host had handled before the connection came", c.verb)
	}
}

func TestAReleaseTakesBackTheWordsOfItsHold(t *testing.T) {
	t.Parallel()
	h := loneHolder()
	h.row.say(Word{Kind: WordHeld})
	h.row.say(Word{Kind: WordNewerFormat})
	h.row.hush()
	h.row.say(Word{Kind: WordLost})
	h.row.listen()
	h.row.say(Word{Kind: WordPending})
	var said []WordKind
	for word, _, _, _ := h.row.next(); word != nil; word, _, _, _ = h.row.next() {
		said = append(said, word.Kind)
	}
	if want := []WordKind{WordNewerFormat, WordPending}; !slices.Equal(said, want) {
		t.Errorf("the host hears %q, want %q", said, want)
	}
}

func TestAnAnswerThatIsNotTakenInGoesBeforeAReleaseThatIsOut(t *testing.T) {
	t.Parallel()
	h, now := loneHolder(), time.Now()
	h.held, h.epoch = true, 7
	h.row.flow()
	h.row.add(nil, []*entry{{id: "one", order: 2, item: Item{Copy: &Copy{ID: "one"}}}}, false)
	_, started, given, _ := h.row.next()
	h.release(7, now.Add(-time.Minute))
	h.asking = h.nextAsk(now)
	if h.asking == nil || h.asking.verb != native.RoleCallVerbRelease {
		t.Fatalf("the call after the bound is %+v, want the release", h.asking)
	}
	h.row.answer(started, given, Handled)
	h.connected(&link{}, false)
	if c := h.asking; c != nil {
		t.Errorf("a %s goes again on the new connection beside the receipt of what the host had handled before it came", c.verb)
	}
}
