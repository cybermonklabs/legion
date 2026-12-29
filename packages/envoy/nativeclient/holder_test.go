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
	h.held, h.owes, h.epoch = true, true, 7
	h.row.flow()
	h.row.add(nil, []*entry{{id: "one", order: 2, item: Item{Copy: &Copy{ID: "one"}}}}, false)
	_, started, given, _ := h.row.next()
	h.release(now.Add(time.Minute))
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
	h.held, h.owes, h.epoch = true, true, 7
	h.release(now)
	old := h.nextAsk(now)
	h.asking = old
	h.giveUp(8, now)
	old.react(verdict{do: settled})
	if !h.releasing || !h.held || h.epoch != 8 {
		t.Errorf("after the answer for epoch 7 a release is owed %t, and the role is held %t under epoch %d, want both for 8", h.releasing, h.held, h.epoch)
	}
}

func TestAnAnswerThatIsNotTakenInHasItsTimeOnANewConnection(t *testing.T) {
	t.Parallel()
	h, now := loneHolder(), time.Now()
	h.held, h.owes, h.epoch = true, true, 7
	h.row.flow()
	h.row.add(nil, []*entry{{id: "one", order: 2, item: Item{Copy: &Copy{ID: "one"}}}}, false)
	_, started, given, _ := h.row.next()
	h.release(now.Add(-time.Minute))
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
	h.held, h.owes, h.epoch = true, true, 7
	h.row.flow()
	h.row.add(nil, []*entry{{id: "one", order: 2, item: Item{Copy: &Copy{ID: "one"}}}}, false)
	_, started, given, _ := h.row.next()
	h.release(now.Add(-time.Minute))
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

func TestAnOlderAnswerLeavesTheClaimOfTheWishAsItIs(t *testing.T) {
	t.Parallel()
	for name, v := range map[string]verdict{
		"pending": {do: pend}, "held for a dead epoch": {do: hold, epoch: 3}, "claim in turn": {do: claimInTurn}, "claim softly": {do: claimSoftly},
	} {
		for _, out := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, the claim is out %t", name, out), func(t *testing.T) {
				t.Parallel()
				h := loneHolder()
				h.dead, h.lastAgain = 3, time.Now()
				older := &call{verb: native.RoleCallVerbClaim, wish: h.wish.number}
				h.claimed(false)
				if out {
					h.asking = h.nextAsk(time.Now())
				}
				h.react(older, v)
				if !h.wish.open || h.claimIsDue() == out || h.claimDue == out {
					t.Errorf("the wish is open %t, and its claim is due %t at %s, want it due %t", h.wish.open, h.claimDue, h.claimAt, !out)
				}
			})
		}
	}
}

func TestNewRightsForgetAnOlderBlindClaim(t *testing.T) {
	t.Parallel()
	for _, older := range []bool{false, true} {
		h := loneHolder()
		h.claimed(true)
		h.asking = h.newAsk(afterBlind)
		if older {
			h.claimed(false)
		}
		h.connected(&link{}, true)
		if h.wish.blind == older {
			t.Errorf("the host has asked again %t: the holder is asked for the claim without an epoch %t, want %t", older, h.wish.blind, !older)
		}
	}
}

func TestAClaimByForceTakesThePlaceOfASoftOne(t *testing.T) {
	t.Parallel()
	h := loneHolder()
	h.claimed(false)
	h.claimed(true)
	if c := h.nextAsk(time.Now()); c == nil || c.why != beforeForce {
		t.Fatalf("the call for a claim by force is %+v, want a look before it", c)
	}
	h.wish.seenRead = true
	h.askBlindly()
	if c := h.nextAsk(time.Now()); c == nil || c.why != afterBlind {
		t.Errorf("the call after a claim without an epoch that has no answer is %+v, want a look", c)
	}
	if h.claimDue {
		t.Error("the soft claim is due beside the claim by force")
	}
}

func TestALookBeforeAnOlderClaimByForceDoesNotGoAgain(t *testing.T) {
	t.Parallel()
	h := loneHolder()
	h.claimed(true)
	look := h.nextAsk(time.Now())
	if h.needless(look) {
		t.Fatal("the look before the claim by force is needless")
	}
	h.claimed(true)
	if !h.needless(look) {
		t.Error("the look for the first claim by force goes again after the second one")
	}
}

func TestAPageThatTheRowDoesNotTakeEndsNoTime(t *testing.T) {
	t.Parallel()
	h := loneHolder()
	h.row.flow()
	h.row.asked["one"] = time.Now()
	h.row.anew = true
	h.row.readToTheEnd()
	if h.row.oldest().IsZero() {
		t.Error("the time of a message is forgotten by a page that the row did not take")
	}
	h.row.anew = false
	h.row.readToTheEnd()
	if !h.row.oldest().IsZero() {
		t.Error("the time of a message that is gone stays")
	}
}

func TestALookAtALeaseThatWasHandedBack(t *testing.T) {
	t.Parallel()
	for _, seen := range []uint64{7, 8} {
		t.Run(fmt.Sprintf("it names the epoch %d", seen), func(t *testing.T) {
			t.Parallel()
			h := loneHolder()
			h.wanted, h.held, h.owes, h.epoch = true, true, true, 8
			h.decided(&call{verb: native.RoleCallVerbRead, why: beside}, verdict{do: claimSoftly, epoch: seen})
			if h.hasLease() == (seen == 8) {
				t.Errorf("the session holds the epoch 8 %t after the look", h.hasLease())
			}
			h.released(native.RoleReleaseModeRelease)
			if h.releasing == (seen == 8) {
				t.Errorf("a release of the epoch 8 is owed %t", h.releasing)
			}
		})
	}
}

func TestANewerEpochEndsTheReleaseOfTheOneBefore(t *testing.T) {
	t.Parallel()
	h, now := loneHolder(), time.Now()
	h.wanted, h.held, h.owes, h.epoch = true, true, true, 7
	h.release(now)
	h.hold(9, now)
	if h.releasing || !h.hasLease() || h.epoch != 9 {
		t.Errorf("a release is owed %t, and the session holds the epoch %d %t, want a whole hold of 9", h.releasing, h.epoch, h.hasLease())
	}
	h.decided(&call{verb: native.RoleCallVerbClaim, why: renewal}, verdict{do: hold, epoch: 8})
	if !h.hasLease() || h.epoch != 9 {
		t.Errorf("after an older claim is answered the session holds the epoch %d %t, want 9", h.epoch, h.hasLease())
	}
}
