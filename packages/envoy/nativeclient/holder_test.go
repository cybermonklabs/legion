package nativeclient

import (
	"context"
	"fmt"
	"log/slog"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

type nobody struct{}

func (nobody) Give(context.Context, Item, func(Answer) uint64) error { return nil }
func (nobody) Tell(Word)                                             {}

func loneHolder() *holder {
	return newHolder(&Session{
		clock: clock.Real(), times: DefaultTimes(), log: slog.New(slog.DiscardHandler), cfg: Config{Host: nobody{}},
	}, Role{Project: "ACME", Name: "reviewer"})
}

func TestNewRightsStopWhatWaitsBeforeTheyAreGiven(t *testing.T) {
	t.Parallel()
	h := loneHolder()
	h.s.roles, h.s.turn = map[Role]*holder{h.role: h}, make(chan struct{}, 1)
	h.row.flow()
	h.row.add([]*entry{{id: "one", place: place{seq: 1}, item: Item{Copy: &Copy{ID: "one"}}}}, 1, false)
	h.s.SetRights(Rights{Context: "another"})
	if _, started, _, _ := h.row.next(); started != nil {
		t.Errorf("once SetRights has returned the host is given message %q, which was read under the older rights", started.id)
	}
}

func TestNewRightsAreSeenOnlyOnceEveryRowStands(t *testing.T) {
	t.Parallel()
	first, second := loneHolder(), loneHolder()
	second.role.Name = "tester"
	for _, run := range []struct {
		name       string
		busy, next *holder
	}{{"the first row is busy", first, second}, {"the second row is busy", second, first}} {
		t.Run(run.name, func(t *testing.T) {
			s := &Session{turn: make(chan struct{}, 1), roles: map[Role]*holder{first.role: first, second.role: second}}
			for _, h := range s.roles {
				h.row.flow()
			}
			set := make(chan struct{})
			run.busy.row.mu.Lock()
			go func() {
				defer close(set)
				s.SetRights(Rights{Context: "another"})
			}()
			for held := 0; held < 10_000; runtime.Gosched() {
				if !s.mu.TryLock() {
					held++
					continue
				}
				seen := s.changes
				s.mu.Unlock()
				if seen != 0 {
					t.Error("the new rights can be read while a row still flows")
					break
				}
				held = 0
			}
			run.busy.row.mu.Unlock()
			<-set
			if run.busy.row.flows || run.next.row.flows {
				t.Error("a row still flows once SetRights has returned")
			}
		})
	}
}

type closes struct {
	Connection
	close func()
}

func (c closes) Close() { c.close() }

func TestNothingGoesOutOnceTheConnectionCloses(t *testing.T) {
	t.Parallel()
	h := loneHolder()
	h.s.roles = map[Role]*holder{h.role: h}
	h.row.flow()
	h.row.add([]*entry{{id: "one", place: place{seq: 1}, item: Item{Copy: &Copy{ID: "one"}}}}, 1, false)
	closed := false
	h.s.down(&link{s: h.s, stop: func() {}, conn: closes{close: func() {
		closed = true
		if _, started, _, _ := h.row.next(); started != nil {
			t.Errorf("while the connection closes the host is given message %q, which was read over it", started.id)
		}
	}}}, false)
	if !closed {
		t.Error("the connection is not closed")
	}
}

func TestAPageTakenInAfterTheMailStoodStillIsDroppedWithItsConnection(t *testing.T) {
	t.Parallel()
	h := loneHolder()
	h.wanted, h.held, h.owes, h.epoch = true, true, true, 7
	h.row.flow()
	h.row.stop()
	h.row.add([]*entry{{id: "one", place: place{seq: 1}, item: Item{Copy: &Copy{ID: "one"}}}}, 1, false)
	h.disconnected(false)
	h.row.flow()
	h.row.add(nil, 1, false)
	if _, started, _, _ := h.row.next(); started != nil {
		t.Errorf("over the new connection the host gets message %q, which only a page of the old one brought", started.id)
	}
}

func TestGapsBehindAMessageKeepTheirOrderHoweverManyThereAre(t *testing.T) {
	t.Parallel()
	const gaps = 2000
	message := func(seq uint64) []*entry {
		id := fmt.Sprint("message ", seq)
		return []*entry{{id: id, place: place{seq: seq}, item: Item{Copy: &Copy{ID: id}}}}
	}
	gap := func(i int) time.Time { return time.UnixMilli(int64(i)) }
	for _, through := range []uint64{3, 4} {
		t.Run(fmt.Sprint("the new reading has reached ", through), func(t *testing.T) {
			t.Parallel()
			r := loneHolder().row
			gives := func(want string) func(Answer) {
				t.Helper()
				_, e, given, _ := r.next()
				if e == nil {
					t.Fatalf("the host gets nothing, want %q", want)
				}
				if e.id != want {
					t.Fatalf("the host gets %q, want %q", e.id, want)
				}
				return func(a Answer) { r.answer(e, given, a) }
			}
			r.flow()
			r.add(message(3), 3, false)
			first := gives("message 3")
			for i := range gaps {
				r.owes(Item{Gap: gap(i)}, 3)
			}
			r.stop()
			r.flow()
			if through == 3 {
				r.add(nil, 3, false)
			} else {
				r.add(message(4), 4, false)
			}
			first(Handled)
			for i := range gaps - 2 {
				gives(gap(i).String())(Handled)
			}
			earlier, later := gives(gap(gaps-2).String()), gives(gap(gaps-1).String())
			earlier(NotNow)
			if _, e, _, rest := r.next(); e != nil || rest != 0 {
				t.Errorf("while the host has the later gap, the earlier one that it put off is due in %v", rest)
			}
			later(Handled)
			if _, e, _, rest := r.next(); e != nil || rest <= 0 {
				t.Errorf("once the host has answered both gaps, the earlier one is due in %v, want a pause", rest)
			}
		})
	}
}

func TestAPageOfOlderRightsStillEndsItsEpoch(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		answer native.RoleCatchupAnswer
		ends   bool
	}{
		{native.RoleCatchupAnswer{Result: native.RoleCatchupResultSuperseded}, true},
		{native.RoleCatchupAnswer{Result: native.RoleCatchupResultClaimAgain}, true},
		{native.RoleCatchupAnswer{Result: native.RoleCatchupResultNotAllowed}, false},
		{native.RoleCatchupAnswer{Result: native.RoleCatchupResultPage, GapAt: 1000}, false},
	} {
		t.Run(run.answer.Result, func(t *testing.T) {
			t.Parallel()
			h, now := loneHolder(), time.Now()
			h.wanted, h.held, h.owes, h.epoch = true, true, true, 7
			h.link = &link{s: h.s}
			h.s.changes = 1
			c := h.newRead(now)
			c.open, c.went = 1, now
			h.reading = c
			raw, err := native.EncodeRoleCatchupAnswer(run.answer)
			if err != nil {
				t.Fatal(err)
			}
			h.answered(c, 1, raw, nil)
			if h.hasLease() == run.ends || h.forbidden {
				t.Errorf("a page of older rights says %s, and the epoch is usable %t and the role forbidden %t, want it to end %t and never forbidden", run.answer.Result, h.hasLease(), h.forbidden, run.ends)
			}
			if n := len(h.row.entries); n != 0 {
				t.Errorf("a page of older rights brings %d items for the host, want none", n)
			}
		})
	}
}

func TestAPageOfOlderRightsThatWasGivenUpEndsNoLaterEpoch(t *testing.T) {
	t.Parallel()
	for _, result := range []string{native.RoleCatchupResultSuperseded, native.RoleCatchupResultClaimAgain} {
		t.Run(result, func(t *testing.T) {
			t.Parallel()
			h, now := loneHolder(), time.Now()
			h.wanted, h.held, h.owes, h.epoch = true, true, true, 7
			h.link = &link{s: h.s}
			h.s.changes = 1
			c := h.newRead(now)
			c.open, c.went = 1, now
			c.stop()
			h.epoch = 8
			raw, err := native.EncodeRoleCatchupAnswer(native.RoleCatchupAnswer{Result: result})
			if err != nil {
				t.Fatal(err)
			}
			h.answered(c, 1, raw, nil)
			if !h.hasLease() || h.epoch != 8 {
				t.Errorf("a page of epoch 7 that was given up says %s, and epoch %d is usable %t, want epoch 8 usable", result, h.epoch, h.hasLease())
			}
		})
	}
}

func TestAReceiptOfOlderRightsEndsNoEpoch(t *testing.T) {
	t.Parallel()
	for _, result := range []string{native.RoleEndResultSuperseded, native.RoleEndResultClaimAgain} {
		t.Run(result, func(t *testing.T) {
			t.Parallel()
			h, now := loneHolder(), time.Now()
			h.wanted, h.held, h.owes, h.epoch = true, true, true, 7
			h.link = &link{s: h.s}
			h.s.changes = 1
			c := h.newEnd("one", 1, nil)
			c.open, c.went = 1, now
			h.ends["one"] = c
			raw, err := native.EncodeRoleEndAnswer(native.RoleEndAnswer{Result: result})
			if err != nil {
				t.Fatal(err)
			}
			h.answered(c, 1, raw, nil)
			if !h.hasLease() || h.ends["one"] == nil {
				t.Errorf("a receipt of older rights is answered %s, and the epoch is usable %t and the receipt still owed %t, want both", result, h.hasLease(), h.ends["one"] != nil)
			}
		})
	}
}

func TestAReleaseWaitsForAnAnswerThatIsNotTakenIn(t *testing.T) {
	t.Parallel()
	h, now := loneHolder(), time.Now()
	h.held, h.owes, h.epoch = true, true, 7
	h.row.flow()
	h.row.add([]*entry{{id: "one", place: place{seq: 1}, item: Item{Copy: &Copy{ID: "one"}}}}, 1, false)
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
	h.held, h.owes, h.epoch = true, true, 7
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
	h.held, h.owes, h.epoch = true, true, 7
	h.row.flow()
	h.row.add([]*entry{{id: "one", place: place{seq: 1}, item: Item{Copy: &Copy{ID: "one"}}}}, 1, false)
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
	h.held, h.owes, h.epoch = true, true, 7
	h.row.flow()
	h.row.add([]*entry{{id: "one", place: place{seq: 1}, item: Item{Copy: &Copy{ID: "one"}}}}, 1, false)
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
