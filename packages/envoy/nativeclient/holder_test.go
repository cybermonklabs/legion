package nativeclient

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"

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
			for held, until := 0, time.Now().Add(10*time.Second); held < 10_000; runtime.Gosched() {
				if time.Now().After(until) {
					t.Error("SetRights does not wait for the row that is busy")
					break
				}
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
	h.known = record{epoch: 7}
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
			_, e, _, rest := r.next()
			if e != nil || rest <= 0 {
				t.Fatalf("once the host has answered both gaps, the earlier one is due in %v, want a pause", rest)
			}
			r.lastAnswer = r.lastAnswer.Add(-rest)
			gives(gap(gaps - 2).String())(Handled)
			if through == 4 {
				gives("message 4")(Handled)
			}
			if _, e, _, _ := r.next(); e != nil {
				t.Errorf("the host gets %q again", e.id)
			}
		})
	}
}

func TestAPageOfOlderRightsStillEndsItsEpoch(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		answer native.RoleCatchupAnswer
		epoch  uint64
		ends   bool
	}{
		{native.RoleCatchupAnswer{Result: native.RoleCatchupResultSuperseded}, 7, true},
		{native.RoleCatchupAnswer{Result: native.RoleCatchupResultSuperseded}, 8, false},
		{native.RoleCatchupAnswer{Result: native.RoleCatchupResultClaimAgain}, 7, true},
		{native.RoleCatchupAnswer{Result: native.RoleCatchupResultClaimAgain}, 8, false},
		{native.RoleCatchupAnswer{Result: native.RoleCatchupResultNotAllowed}, 7, false},
		{native.RoleCatchupAnswer{Result: native.RoleCatchupResultPage, GapAt: 1000}, 7, false},
	} {
		t.Run(fmt.Sprintf("%s, the epoch is now %d", run.answer.Result, run.epoch), func(t *testing.T) {
			t.Parallel()
			h, now := loneHolder(), time.Now()
			h.wanted, h.held, h.owes = true, true, true
			h.newEpoch(7)
			h.known = record{epoch: 7}
			h.link = &link{s: h.s}
			h.s.changes = 1
			c := h.newRead(now)
			c.open, c.knew, c.went = 1, 7, now
			h.reading = c
			h.newEpoch(run.epoch)
			h.known = record{epoch: run.epoch}
			raw, err := native.EncodeRoleCatchupAnswer(run.answer)
			if err != nil {
				t.Fatal(err)
			}
			isAnswered(h, c, 1, raw, nil)
			if h.hasLease() == run.ends || h.forbidden {
				t.Errorf("a page of older rights says %s of epoch 7, and epoch %d is usable %t and the role forbidden %t, want it to end %t and never forbidden", run.answer.Result, run.epoch, h.hasLease(), h.forbidden, run.ends)
			}
			if n := len(h.row.entries); n != 0 {
				t.Errorf("a page of older rights brings %d items for the host, want none", n)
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
			h.wanted, h.held, h.owes = true, true, true
			h.newEpoch(7)
			h.known = record{epoch: 7}
			h.link = &link{s: h.s}
			h.s.changes = 1
			c := h.newEnd("one", 1, nil)
			c.open, c.knew, c.went = 1, 7, now
			h.ends["one"] = c
			raw, err := native.EncodeRoleEndAnswer(native.RoleEndAnswer{Result: result})
			if err != nil {
				t.Fatal(err)
			}
			isAnswered(h, c, 1, raw, nil)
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
	h.known = record{epoch: 7}
	h.row.flow()
	h.row.add([]*entry{{id: "one", place: place{seq: 1}, item: Item{Copy: &Copy{ID: "one"}}}}, 1, false)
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

func TestAReleaseWaitsForTheLookBesideIt(t *testing.T) {
	t.Parallel()
	h, now := loneHolder(), time.Now()
	h.asking = h.newRelease()
	look := h.newAsk(beside)
	look.open, look.went = 1, now
	h.looks = []*call{look}
	again := h.asking
	goes := func() bool {
		h.asking = nil
		first := h.mayAsk()
		h.asking = again
		if first != slices.Contains(h.sendable(), again) {
			t.Errorf("beside the look a release may go for the first time: %t, and again: %t", first, !first)
		}
		return first
	}
	if goes() {
		t.Error("the release goes beside a look that has no answer")
	}
	h.ending = true
	if !goes() {
		t.Error("the release waits for a look at the program's end")
	}
	h.ending = false
	for name, frees := range map[string]func(){
		"the look is answered":           func() { look.open = 0 },
		"the look has had its 5 seconds": func() { look.open, look.went = 1, now.Add(-h.s.times.Repeat) },
	} {
		look.open, look.went = 1, now
		if frees(); !goes() {
			t.Errorf("%s, and the release still waits", name)
		}
	}
}

func TestTheNextPageWaitsUntilTheHostHasTheLastCopy(t *testing.T) {
	t.Parallel()
	failed := errors.New("the host is gone")
	handled, notNow := Handled, NotNow
	for name, run := range map[string]struct {
		inside *Answer
		err    error
		reads  bool
	}{
		"given":                             {nil, nil, true},
		"given and handled inside the call": {&handled, nil, true},
		"given and put off inside the call": {&notNow, nil, false},
		"not given":                         {nil, failed, false},
		"handled inside a call that fails":  {&handled, failed, true},
		"put off inside a call that fails":  {&notNow, failed, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := loneHolder()
			h.held, h.epoch, h.readWanted = true, 7, true
			h.known = record{epoch: 7}
			h.row.flow()
			h.row.add([]*entry{{id: "one", place: place{seq: 1}, item: Item{Copy: &Copy{ID: "one"}}}}, 1, false)
			_, started, given, _ := h.row.next()
			if h.mayRead() {
				t.Error("the next page may go before the host is called with the last copy")
			}
			if run.inside != nil {
				h.row.answer(started, given, *run.inside)
				if h.mayRead() {
					t.Error("the next page may go before the call with the last copy has ended")
				}
			}
			woken := 0
			h.row.changed = func() {
				if h.row.mu.TryLock() {
					h.row.mu.Unlock()
					woken++
					if h.mayRead() != run.reads {
						t.Errorf("the holder is woken, and the next page may go: %t, want %t", !run.reads, run.reads)
					}
				}
			}
			h.row.gave(started, given, run.err)
			if woken == 0 {
				t.Error("nobody wakes the holder once the call has ended")
			}
		})
	}
}

func TestACopyOfAnOlderReadingHoldsUpNoNewOne(t *testing.T) {
	t.Parallel()
	h := loneHolder()
	one := func() []*entry {
		return []*entry{{id: "one", place: place{seq: 1}, item: Item{Copy: &Copy{ID: "one"}}}}
	}
	h.held, h.epoch, h.readWanted = true, 7, true
	h.known = record{epoch: 7}
	h.row.flow()
	h.row.add(one(), 1, false)
	_, started, given, _ := h.row.next()
	h.row.stop()
	h.row.flow()
	if !h.mayRead() {
		t.Error("a new reading waits for a copy of the one before")
	}
	h.row.add(one(), 1, false)
	if h.mayRead() {
		t.Error("the new reading's next page may go before the host has the copy that its first page names")
	}
	h.row.gave(started, given, nil)
	if !h.mayRead() {
		t.Error("the next page waits, and the host has every copy")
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
	h.known = record{epoch: 7}
	h.release(now)
	old := h.nextAsk(now)
	h.asking = old
	h.known = record{epoch: 8}
	h.giveUp(8, now)
	old.react(verdict{do: settled}, counts)
	if !h.releasing || !h.held || h.epoch != 8 {
		t.Errorf("after the answer for epoch 7 a release is owed %t, and the role is held %t under epoch %d, want both for 8", h.releasing, h.held, h.epoch)
	}
}

func TestALeaseThatIsFoundAgainGivesTheHostNoMoreTime(t *testing.T) {
	t.Parallel()
	h, now := loneHolder(), time.Now()
	h.known = record{epoch: 7}
	h.finds(7, now)
	by := h.releaseBy
	if !h.releasing || !by.After(now) {
		t.Fatalf("the lease that the host does not want is released %t, by %s", h.releasing, by)
	}
	for _, run := range []struct {
		epoch uint64
		want  time.Time
	}{{7, by}, {8, by.Add(time.Second)}} {
		h.known = record{epoch: run.epoch}
		if h.finds(run.epoch, now.Add(time.Second)); !h.releaseBy.Equal(run.want) {
			t.Errorf("a second later the lease is found under epoch %d, and its release waits until %s, want %s", run.epoch, h.releaseBy, run.want)
		}
	}
}

func TestTheReceiptsOfADeadEpochLookOnce(t *testing.T) {
	t.Parallel()
	h, now := loneHolder(), time.Now()
	l, sent := loneLink(h.s)
	h.link, h.s.ctx = l, t.Context()
	h.wanted, h.held, h.owes, h.epoch = true, true, true, 8
	h.known = record{epoch: 8}
	superseded, err := native.EncodeRoleEndAnswer(native.RoleEndAnswer{Result: native.RoleEndResultSuperseded})
	if err != nil {
		t.Fatal(err)
	}
	var receipts []*call
	for i, id := range []string{"one", "two"} {
		h.end(id, uint64(i+1), nil, now)
		h.ends[id].open, h.ends[id].went = uint64(i+1), now
		receipts = append(receipts, h.ends[id])
	}
	isAnswered(h, receipts[0], 1, superseded, nil)
	h.step()
	by := h.lossBy
	if !slices.Equal(*sent, []string{native.RoleCallVerbRead}) || by.IsZero() {
		t.Fatalf("after the first receipt is superseded %v go out, and the loss is told by %s, want one look", *sent, by)
	}
	isAnswered(h, receipts[1], 2, superseded, nil)
	h.step()
	if !slices.Equal(*sent, []string{native.RoleCallVerbRead}) || !h.lossBy.Equal(by) {
		t.Errorf("after the second receipt of the same epoch %v have gone out, and the loss is told by %s, want the one look and %s", *sent, h.lossBy, by)
	}
}

func TestAnAnswerThatIsNotTakenInHasItsTimeOnANewConnection(t *testing.T) {
	t.Parallel()
	h, now := loneHolder(), time.Now()
	h.held, h.owes, h.epoch = true, true, 7
	h.known = record{epoch: 7}
	h.row.flow()
	h.row.add([]*entry{{id: "one", place: place{seq: 1}, item: Item{Copy: &Copy{ID: "one"}}}}, 1, false)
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
	h.known = record{epoch: 7}
	h.row.flow()
	h.row.add([]*entry{{id: "one", place: place{seq: 1}, item: Item{Copy: &Copy{ID: "one"}}}}, 1, false)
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
				h.known, h.lastAgain = record{epoch: 3, over: true}, time.Now()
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
			h.known = record{epoch: 8}
			h.s.cfg.Session, h.s.cfg.ClientInstanceID = loneSession, "process-1"
			look := h.newAsk(beside)
			look.open, look.went, look.knew = 1, time.Now(), 8
			isAnswered(h, look, 1, leaseRead(t, native.RoleLeaseRead{Result: native.LeaseResultLease, HolderEpoch: seen, Holder: &native.RoleLeaseHolder{
				Session: loneSession, ClientInstanceID: "process-1", HolderState: native.HolderLive, HandedBack: true,
			}}), nil)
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
	h.known = record{epoch: 7}
	h.release(now)
	holds(h, 9, now)
	if h.releasing || !h.hasLease() || h.epoch != 9 {
		t.Errorf("a release is owed %t, and the session holds the epoch %d %t, want a whole hold of 9", h.releasing, h.epoch, h.hasLease())
	}
	h.decided(&call{verb: native.RoleCallVerbClaim, why: renewal}, verdict{do: hold, epoch: 8}, counts)
	if !h.hasLease() || h.epoch != 9 {
		t.Errorf("after an older claim is answered the session holds the epoch %d %t, want 9", h.epoch, h.hasLease())
	}
}

func TestARefusalThatIsLate(t *testing.T) {
	t.Parallel()
	names := func(h *holder, age time.Duration, holder *native.RoleLeaseHolder) {
		h.known.takes(try{went: time.Now().Add(-age), knew: h.known.epoch}, verdict{named: true, holder: holder})
	}
	other := &native.RoleLeaseHolder{Session: "s3", ClientInstanceID: "p3", HolderState: "live"}
	for name, run := range map[string]struct {
		session string
		before  func(h *holder)
		claims  bool
		looks   bool
		lost    bool
	}{
		"nobody has the role":                       {claims: true},
		"nobody has it, and it was pending":         {session: "s1", claims: true},
		"another session has it":                    {before: func(h *holder) { names(h, 0, other) }, lost: true},
		"an older look named nobody":                {before: func(h *holder) { names(h, 0, other); names(h, time.Second, nil) }, lost: true},
		"the host has asked again":                  {before: func(h *holder) { h.newWish(wish{open: true, force: true}) }},
		"the session has the lease":                 {before: func(h *holder) { h.held, h.epoch, h.known = true, 8, record{epoch: 8} }},
		"the program ends":                          {before: func(h *holder) { h.newWish(wish{}); h.ending = true }},
		"a look waits for a claim without an epoch": {before: func(h *holder) { h.wish.blind = true }, looks: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := loneHolder()
			h.s.cfg.Session, h.s.cfg.ClientInstanceID = "s1", "p1"
			h.claimed(false)
			c := h.nextAsk(time.Now())
			c.open, c.went = 1, time.Now().Add(-3*time.Second)
			names(h, 2*time.Second, nil)
			if run.before != nil {
				run.before(h)
			}
			raw, err := native.EncodeRoleClaimAnswer(native.RoleClaimAnswer{
				Result: native.RoleClaimResultRefused, Reason: native.RoleClaimRefusalHeldByOther,
				Holder: &native.RoleLeaseHolder{Session: cmp.Or(run.session, "s2"), ClientInstanceID: "p2", HolderState: "live"},
			})
			if err != nil {
				t.Fatal(err)
			}
			isAnswered(h, c, 1, raw, nil)
			h.serveWish(time.Now())
			if h.claimDue != run.claims || h.wish.blind != run.looks || h.wish.open != (run.claims || run.looks || name == "the host has asked again") {
				t.Errorf("one more claim is due %t, want %t; a look goes for the wish %t, want %t; the wish is open %t", h.claimDue, run.claims, h.wish.blind, run.looks, h.wish.open)
			}
			if told := h.told == WordLost; told != run.lost || run.lost && h.loser.Session != "s3" || h.told == WordPending {
				t.Errorf("the host hears %q by %q, want a loss %t", h.told, h.loser.Session, run.lost)
			}
		})
	}
}

func TestAnOvertakenRefusalInTheSessionsOwnNameLeavesANewerHold(t *testing.T) {
	t.Parallel()
	h, now := loneHolder(), time.Now()
	h.s.cfg.Session, h.s.cfg.ClientInstanceID = loneSession, "process-1"
	h.claimed(false)
	holds(h, 8, now)
	h.wish.open = true
	c := h.newClaim(routine)
	h.asking, c.open, c.went = c, 1, now.Add(-time.Second)
	h.lastClaim.number = 1
	raw, err := native.EncodeRoleClaimAnswer(native.RoleClaimAnswer{
		Result: native.RoleClaimResultRefused, Reason: native.RoleClaimRefusalHeldByOther,
		Holder: &native.RoleLeaseHolder{Session: loneSession, ClientInstanceID: "process-1", HolderState: native.HolderLive},
	})
	if err != nil {
		t.Fatal(err)
	}
	isAnswered(h, c, 1, raw, nil)
	h.serveWish(now)
	if !h.hasLease() || h.epoch != 8 || h.claimDue || h.wish.open {
		t.Errorf("the session holds the epoch %d %t, a claim is due %t, and the wish is open %t, want the hold of 8 and nothing more", h.epoch, h.hasLease(), h.claimDue, h.wish.open)
	}
}

func TestAnOpenWishEndsOnlyOnceItsOwnClaimIsAnswered(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]struct {
		set           func(*holder, time.Time)
		claims, isEnd bool
	}{
		"nothing serves it": {set: func(*holder, time.Time) {}, claims: true},
		"another session has the role, and its claim has no answer yet": {set: func(h *holder, now time.Time) {
			h.known = record{epoch: 8, over: true, holder: &native.RoleLeaseHolder{Session: "s3", ClientInstanceID: "p3"}, asked: now}
		}, claims: true},
		"another session has the role, and its claim was refused": {set: func(h *holder, now time.Time) {
			h.known = record{epoch: 8, over: true, holder: &native.RoleLeaseHolder{Session: "s3", ClientInstanceID: "p3"}, asked: now}
			h.wish.answered = true
		}, isEnd: true},
		"the session holds the role, and its claim was refused": {set: func(h *holder, _ time.Time) {
			h.held, h.epoch, h.known, h.wish.answered = true, 8, record{epoch: 8}, true
		}, isEnd: true},
		"the session is the last known holder, and its epoch is over": {set: func(h *holder, now time.Time) {
			h.epoch, h.known = 8, record{epoch: 8, over: true, holder: &native.RoleLeaseHolder{Session: loneSession, ClientInstanceID: "process-1"}, asked: now}
		}, claims: true},
		"the service told its claim to wait": {set: func(h *holder, now time.Time) {
			h.asking = h.newClaim(routine)
			h.asking.went, h.asking.paused, h.asking.at = now, true, now.Add(30*time.Minute)
		}},
		"its claim waits for its turn": {set: func(h *holder, now time.Time) { h.claimSoon(now.Add(time.Minute), routine) }},
		"a release has no answer yet": {set: func(h *holder, now time.Time) {
			h.held, h.epoch, h.known = true, 8, record{epoch: 8}
			h.release(now)
			h.asking = h.newRelease()
			h.asking.open, h.asking.went, h.asking.at = 1, now.Add(-6*time.Second), now.Add(time.Minute)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h, now := loneHolder(), time.Now()
			l, sent := loneLink(h.s)
			h.link, h.s.ctx = l, t.Context()
			h.claimed(false)
			h.claimDue = false
			run.set(h, now)
			h.step()
			if got := slices.Contains(*sent, native.RoleCallVerbClaim); got != run.claims || h.wish.open == run.isEnd {
				t.Errorf("%v go out, and the wish is open %t, want a claim %t and the wish at its end %t", *sent, h.wish.open, run.claims, run.isEnd)
			}
			h.disconnected(true)
		})
	}
}

func TestAnEpochIsOverWhereverTheRoleGoes(t *testing.T) {
	t.Parallel()
	for name, ends := range map[string]func(*holder){
		"another process of the session has the role": func(h *holder) {
			h.decided(&call{verb: native.RoleCallVerbRead, why: beside}, verdict{do: pend}, counts)
		},
		"a look before a claim by force finds no lease": func(h *holder) {
			h.claimed(true)
			look := h.nextAsk(time.Now())
			look.open, look.knew = 1, h.epoch
			raw, err := native.EncodeRoleLeaseRead(native.RoleLeaseRead{Result: native.LeaseResultNoLease})
			if err != nil {
				panic(err)
			}
			isAnswered(h, look, 1, raw, nil)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := loneHolder()
			h.wanted, h.held, h.owes, h.epoch = true, true, true, 8
			h.known = record{epoch: 8}
			ends(h)
			h.released(native.RoleReleaseModeRelease)
			if h.releasing {
				t.Error("the host gives the role up, and a release goes for an epoch that is over")
			}
		})
	}
}

func TestAnEpochThatArrivesAfterNotAllowedGoesBackAtOnce(t *testing.T) {
	t.Parallel()
	h, now := loneHolder(), time.Now()
	h.row.flow()
	h.row.add([]*entry{{id: "one", place: place{seq: 1}, item: Item{Copy: &Copy{ID: "one"}}}}, 1, false)
	if _, started, _, _ := h.row.next(); started == nil {
		t.Fatal("the host gets no message")
	}
	h.forbidden = true
	h.known = record{epoch: 9}
	h.giveUp(9, now)
	if c := h.nextAsk(now); c == nil || c.verb != native.RoleCallVerbRelease || c.epoch != 9 {
		t.Errorf("beside a call that the host has open the next call is %+v, want the release of 9", c)
	}
}

func TestOnlyTheFirstLookThatNamesAnEpochCounts(t *testing.T) {
	t.Parallel()
	h, now := loneHolder(), time.Now()
	answerLook(h, now, 5)
	h.out = []try{{number: 1, went: now.Add(time.Second)}}
	answerLook(h, now.Add(2*time.Second), 5)
	if len(h.out) != 1 {
		t.Error("a claim is settled by a look that names an epoch from before it")
	}
	answerLook(h, now.Add(3*time.Second), 6)
	if len(h.out) != 0 {
		t.Error("a claim is not settled by a look that names a new epoch")
	}
}

type sendOnly struct {
	Connection
	sent *[]string
}

func (c sendOnly) Send(subject string, _ nats.Header, _ []byte, _ string) (Pending, error) {
	*c.sent = append(*c.sent, strings.Split(subject, ".")[3])
	return noAnswer{}, nil
}

type noAnswer struct{}

func (noAnswer) Answer(ctx context.Context) ([]byte, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

const (
	loneSession = "01a2a80a-e8ad-7241-9081-1218b905fdad"
	loneContext = "abababababababababababababababababababababababababababababababab"
)

func loneLink(s *Session) (l *link, sent *[]string) {
	sent = new([]string)
	s.cfg.Session, s.cfg.ClientInstanceID = loneSession, "process-1"
	return &link{s: s, conn: sendOnly{sent: sent}, rights: Rights{Context: loneContext}}, sent
}

func holds(h *holder, epoch uint64, now time.Time) {
	h.known.takes(try{went: now}, verdict{named: true, own: true, epoch: epoch})
	h.hold(epoch, now)
}

func isAnswered(h *holder, c *call, number uint64, raw []byte, err error) {
	h.answered(c, try{number: number, went: c.went, knew: c.knew, link: h.link}, raw, err)
}

func TestAClaimGoesOutOnlyBeforeTheEndBegins(t *testing.T) {
	t.Parallel()
	ends := func(s *Session) {
		s.mu.Lock()
		s.ending = true
		s.mu.Unlock()
	}
	for _, verb := range []string{native.RoleCallVerbClaim, native.RoleCallVerbRead, native.RoleCallVerbReceipt, native.RoleCallVerbRelease} {
		t.Run(verb, func(t *testing.T) {
			t.Parallel()
			l, sent := loneLink(&Session{})
			if _, err := l.call(verb, nil); err != nil || !slices.Equal(*sent, []string{verb}) {
				t.Fatalf("before the end %v go out (%v), want one %s", *sent, err, verb)
			}
			l.s.sending.Lock()
			called := make(chan error)
			go func() {
				_, err := l.call(verb, nil)
				called <- err
			}()
			ends(l.s)
			l.s.sending.Unlock()
			err := <-called
			if stays := errors.Is(err, errOver) && len(*sent) == 1; stays != (verb == native.RoleCallVerbClaim) {
				t.Errorf("a %s waited to go out while the end began: %v went out (%v)", verb, *sent, err)
			}
		})
	}
}

func TestAReceiptGoesOutOnlyBeforeAnotherHolderIsNamed(t *testing.T) {
	t.Parallel()
	for _, first := range []string{"the receipt goes out", "the answer names another session"} {
		t.Run(first+" first", func(t *testing.T) {
			t.Parallel()
			h, now := loneHolder(), time.Now()
			l, sent := loneLink(h.s)
			h.link = l
			h.s.ctx = t.Context()
			h.held, h.owes, h.epoch = true, true, 8
			h.known = record{epoch: 8}
			look := h.newAsk(routine)
			look.open, look.went, look.knew, look.at = 1, now, 8, now.Add(time.Minute)
			h.asking = look
			h.end(loneContext, 1, nil, now)
			answer := func() {
				isAnswered(h, look, 1, leaseRead(t, native.RoleLeaseRead{Result: native.LeaseResultLease, HolderEpoch: 9, Holder: &native.RoleLeaseHolder{
					Session: "01a2a80a-e8ad-7241-9081-1218b905bbb0", ClientInstanceID: "p", HolderState: "live",
				}}), nil)

			}
			var want []string
			if first == "the receipt goes out" {
				h.step()
				want = []string{native.RoleCallVerbReceipt}
			}
			answer()
			for _, c := range h.ends {
				c.at = time.Time{}
			}
			h.step()
			if !slices.Equal(*sent, want) {
				t.Errorf("%v went out, want %v", *sent, want)
			}
		})
	}
}

func TestAnOlderAnswerEndsNoNewerEpoch(t *testing.T) {
	t.Parallel()
	other := &native.RoleLeaseHolder{Session: "01a2a80a-e8ad-7241-9081-1218b905bbb0", ClientInstanceID: "p", HolderState: "live"}
	for _, why := range []purpose{routine, beforeForce} {
		for name, run := range map[string]struct {
			answer native.RoleLeaseRead
			knew   uint64
			ends   bool
		}{
			"no lease, asked before the epoch was known":  {native.RoleLeaseRead{Result: native.LeaseResultNoLease}, 0, false},
			"no lease, asked after it":                    {native.RoleLeaseRead{Result: native.LeaseResultNoLease}, 8, true},
			"another session, with a lower epoch":         {native.RoleLeaseRead{Result: native.LeaseResultLease, Holder: other, HolderEpoch: 7}, 0, false},
			"another session, with a higher epoch":        {native.RoleLeaseRead{Result: native.LeaseResultLease, Holder: other, HolderEpoch: 9}, 0, true},
			"nobody, with the epoch that the session has": {native.RoleLeaseRead{Result: native.LeaseResultLease, HolderEpoch: 8}, 8, true},
		} {
			t.Run(fmt.Sprintf("%s, for %d", name, why), func(t *testing.T) {
				t.Parallel()
				h, now := loneHolder(), time.Now()
				h.wanted, h.held, h.owes, h.epoch = true, true, true, 8
				h.known.epoch = 8
				if why == beforeForce {
					h.newWish(wish{open: true, force: true})
				}
				look := h.newAsk(why)
				look.open, look.went, look.knew = 1, now, run.knew
				h.asking = look
				isAnswered(h, look, 1, leaseRead(t, run.answer), nil)
				if h.hasLease() == run.ends {
					t.Errorf("the session holds the epoch 8 %t after the answer", h.hasLease())
				}
			})
		}
	}
}

func TestTheReleaseOfANewerEpochWaitsForNoOlderOne(t *testing.T) {
	t.Parallel()
	h, now := loneHolder(), time.Now()
	h.ending, h.endSince, h.endUntil = true, now, now.Add(time.Second)
	h.held, h.epoch = true, 1
	h.known = record{epoch: 1}
	h.release(now)
	h.asking = h.newRelease()
	h.asking.open, h.asking.went = 1, now
	h.known = record{epoch: 2}
	h.finds(2, now)
	if c := h.nextAsk(now); !h.mayAsk() || c == nil || c.verb != native.RoleCallVerbRelease || c.epoch != 2 {
		t.Errorf("a call may go %t, and the next one is %+v, want the release of 2", h.mayAsk(), c)
	}
}

func TestALookGoesBesideAReleaseThatWaits(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]struct {
		set  func(*holder, time.Time)
		want bool
	}{
		"the service has named a wait":  {func(h *holder, _ time.Time) { h.asking.paused = true }, true},
		"it has had no answer for long": {func(h *holder, now time.Time) { h.unheard[h.asking.key] = now.Add(-h.s.times.Repeat) }, true},
		"it went out a moment ago":      {func(h *holder, now time.Time) { h.unheard[h.asking.key] = now }, false},
		"it goes again now":             {func(h *holder, now time.Time) { h.asking.paused, h.asking.at = true, now }, false},
		"a look after a loss has had no answer": {func(h *holder, _ time.Time) {
			h.asking.paused = true
			h.looks = []*call{h.newAsk(afterLoss)}
		}, true},
		"a look goes beside it already": {func(h *holder, _ time.Time) {
			h.asking.paused = true
			h.looks = []*call{h.newAsk(beside)}
		}, false},
	} {
		h, now := loneHolder(), time.Now()
		h.link = &link{s: h.s}
		h.held, h.epoch, h.lastClaim.went = true, 1, now
		h.known = record{epoch: 1}
		h.release(now)
		h.asking = h.newRelease()
		h.asking.at = now.Add(30 * time.Minute)
		run.set(h, now)
		h.beat()
		if got := h.hasRoomForALook(now); got != run.want {
			t.Errorf("%s: a look goes beside the release %t, want %t", name, got, run.want)
		}
	}
}

func TestAnAnswerUnderReplacedRightsCountsForNothing(t *testing.T) {
	t.Parallel()
	h, now := loneHolder(), time.Now()
	h.link = &link{s: h.s}
	h.ending, h.endSince, h.endUntil = true, now, now.Add(time.Minute)
	h.out = []try{{number: 1, went: now.Add(-claimSettles)}}
	look := h.newAsk(atEnd)
	look.open, look.went = 2, now
	h.s.changes = 1
	isAnswered(h, look, 2, leaseRead(t, native.RoleLeaseRead{Result: native.LeaseResultNoLease}), nil)
	if len(h.out) != 1 {
		t.Error("a claim is settled by an answer that came after the rights had changed")
	}
	h.s.changes = 0
	isAnswered(h, look, 2, leaseRead(t, native.RoleLeaseRead{Result: native.LeaseResultNoLease}), nil)
	if len(h.out) != 0 {
		t.Error("a claim is not settled by an answer under the present rights")
	}
}

func TestAnOlderLookNamesAHigherEpochAfterALaterRefusal(t *testing.T) {
	t.Parallel()
	holder := func(session string) *native.RoleLeaseHolder {
		return &native.RoleLeaseHolder{Session: session, ClientInstanceID: "p", HolderState: "live"}
	}
	const second, third = "01a2a80a-e8ad-7241-9081-1218b905bbb0", "01a2a80a-e8ad-7241-9081-1218b905ccc0"
	for _, ending := range []bool{false, true} {
		h, now := loneHolder(), time.Now()
		h.wanted, h.ending = true, ending
		claim, look := h.newClaim(routine), h.newAsk(beside)
		claim.open, claim.went, look.open, look.went = 1, now.Add(2*time.Second), 2, now.Add(time.Second)
		h.asking, h.looks = claim, []*call{look}
		raw, err := native.EncodeRoleClaimAnswer(native.RoleClaimAnswer{Result: native.RoleClaimResultRefused, Reason: native.RoleClaimRefusalHeldByOther, Holder: holder(third)})
		if err != nil {
			t.Fatal(err)
		}
		isAnswered(h, claim, 1, raw, nil)
		isAnswered(h, look, 2, leaseRead(t, native.RoleLeaseRead{Result: native.LeaseResultLease, Holder: holder(second), HolderEpoch: 5}), nil)
		if h.told != WordLost || h.loser.Session != second {
			t.Errorf("the session ends %t: the host has heard %s of %s in the end, want the loss to %s", ending, h.told, h.loser.Session, second)
		}
	}
}

func TestARenewalWaitsForTheReadBeforeAClaimByForce(t *testing.T) {
	t.Parallel()
	for _, age := range []time.Duration{0, 5 * time.Second} {
		h, now := loneHolder(), time.Now()
		h.link = &link{s: h.s}
		h.wanted, h.held, h.epoch, h.rightsAt = true, true, 7, now.Add(-time.Minute)
		h.known = record{epoch: 7}
		h.claimed(true)
		h.asking = h.newAsk(beforeForce)
		h.asking.open, h.asking.went = 1, now.Add(-age)
		h.unheard[h.asking.key] = now.Add(-age)
		h.beat()
		if got := h.arriving != nil; got != (age == 5*time.Second) {
			t.Errorf("the read has had its place for %s: a renewal goes beside it %t", age, got)
		}
	}
}

func TestANewReadRetiresTheReadFromBeforeTwoReleases(t *testing.T) {
	t.Parallel()
	h, now := loneHolder(), time.Now()
	h.s.ctx = t.Context()
	h.link, _ = loneLink(h.s)
	h.wanted, h.held, h.owes = true, true, true
	h.newEpoch(7)
	h.known = record{epoch: 7}
	old := h.newRead(now)
	old.open, old.went, old.at = 100, now, now.Add(time.Minute)
	h.reading = old
	h.released(native.RoleReleaseModeRelease)
	h.claimed(false)
	h.asking = h.newClaim(routine)
	h.asking.at = now.Add(time.Minute)
	h.step()
	if h.reading == nil {
		t.Fatal("the renewed hold starts no new read")
	}
	h.released(native.RoleReleaseModeRelease)
	holds(h, 8, now)
	raw, err := native.EncodeRoleCatchupAnswer(native.RoleCatchupAnswer{Result: native.RoleCatchupResultSuperseded})
	if err != nil {
		t.Fatal(err)
	}
	isAnswered(h, old, 100, raw, nil)
	if !h.hasLease() || h.epoch != 8 {
		t.Error("the read from before both releases ends the newer hold")
	}
	h.disconnected(true)
	h.s.work.Wait()
}

func TestTheReadAfterALossCancelsTheEarlierLook(t *testing.T) {
	t.Parallel()
	h, now := loneHolder(), time.Now()
	h.s.ctx = t.Context()
	h.link, _ = loneLink(h.s)
	h.wanted, h.held, h.owes, h.epoch = true, true, true, 7
	h.known = record{epoch: 7}
	old := h.newAsk(beside)
	ctx, cancel := context.WithCancel(t.Context())
	old.open, old.went, old.at, old.cancel = 1, now.Add(-time.Second), now.Add(time.Minute), cancel
	h.looks = []*call{old}
	h.superseded(now)
	h.step()
	if h.losing == nil {
		t.Fatal("the loss starts no read of the holder")
	}
	if ctx.Err() == nil {
		t.Error("the earlier look remains open beside the read after the loss")
	}
	isAnswered(h, old, 1, leaseRead(t, native.RoleLeaseRead{Result: native.LeaseResultLease, HolderEpoch: 8, Holder: &native.RoleLeaseHolder{
		Session: "01a2a80a-e8ad-7241-9081-1218b905bbb0", ClientInstanceID: "p", HolderState: native.HolderLive,
	}}), nil)

	if h.told == WordLost {
		t.Error("the look from before the loss tells the host who holds the role")
	}
	h.disconnected(true)
	h.s.work.Wait()
}

func TestALateLossNamesANewHolderAndEndsAnOlderHold(t *testing.T) {
	t.Parallel()
	const first = "01a2a80a-e8ad-7241-9081-1218b905bbb0"
	const second = "01a2a80a-e8ad-7241-9081-1218b905ccc0"
	for _, run := range []struct{ held, overtaken bool }{{false, false}, {true, false}, {true, true}} {
		h, now := loneHolder(), time.Now()
		h.s.cfg.Session, h.s.cfg.ClientInstanceID = "01a2a80a-e8ad-7241-9081-1218b905aaa0", "mine"
		h.wanted = true
		h.lost(&native.RoleLeaseHolder{Session: first, ClientInstanceID: "first", HolderState: native.HolderLive})
		look := h.newAsk(afterLoss)
		look.open, look.went, look.knew = 1, now.Add(-6*time.Second), 7
		h.losing = look
		h.lost(nil)
		if run.held {
			h.claimed(false)
			holds(h, 9, now)
		}
		if run.overtaken {
			later := h.newAsk(beside)
			later.open, later.went, later.knew = 2, now.Add(-time.Second), 9
			h.looks = append(h.looks, later)
			isAnswered(h, later, 2, leaseRead(t, native.RoleLeaseRead{Result: native.LeaseResultLease, HolderEpoch: 9, Holder: &native.RoleLeaseHolder{
				Session: h.s.cfg.Session, ClientInstanceID: h.s.cfg.ClientInstanceID, HolderState: native.HolderLive,
			}}), nil)

			if !h.hasLease() {
				t.Fatal("a look that names the own hold ends it")
			}
		}
		isAnswered(h, look, 1, leaseRead(t, native.RoleLeaseRead{Result: native.LeaseResultLease, HolderEpoch: 10, Holder: &native.RoleLeaseHolder{
			Session: second, ClientInstanceID: "second", HolderState: native.HolderLive,
		}}), nil)

		if run.held {
			if h.hasLease() || h.told != WordLost || h.loser.Session != second {
				t.Errorf("the newer named holder leaves an older hold, overtaken %t: held %t, word %s, holder %s", run.overtaken, h.hasLease(), h.told, h.loser.Session)
			}
		} else if h.told != WordLost || h.loser.Session != second {
			t.Errorf("the late name leaves the host with %s by %s, want lost by %s", h.told, h.loser.Session, second)
		}
	}
}

func TestAnOlderLookNamesTheHolderOfAHigherEpochWhateverWasSaidSince(t *testing.T) {
	t.Parallel()
	const first, second = "01a2a80a-e8ad-7241-9081-1218b905bbb0", "01a2a80a-e8ad-7241-9081-1218b905ccc0"
	theirs := func(session string) *native.RoleLeaseHolder {
		return &native.RoleLeaseHolder{Session: session, ClientInstanceID: "theirs", HolderState: native.HolderLive}
	}
	claims := func(t *testing.T, h *holder, went time.Time, a native.RoleClaimAnswer) {
		t.Helper()
		raw, err := native.EncodeRoleClaimAnswer(a)
		if err != nil {
			t.Fatal(err)
		}
		c := h.newClaim(routine)
		h.tries++
		c.open, c.went, h.asking = h.tries, went, c
		isAnswered(h, c, c.open, raw, nil)
	}
	for name, since := range map[string]func(*testing.T, *holder, time.Time){
		"a claim is refused": func(t *testing.T, h *holder, went time.Time) {
			claims(t, h, went, native.RoleClaimAnswer{Result: native.RoleClaimResultRefused, Reason: native.RoleClaimRefusalHeldByOther, Holder: theirs(first)})
		},
		"a look finds no lease": func(t *testing.T, h *holder, went time.Time) {
			look := h.newAsk(beside)
			h.tries++
			look.open, look.went = h.tries, went
			h.looks = append(h.looks, look)
			isAnswered(h, look, look.open, leaseRead(t, native.RoleLeaseRead{Result: native.LeaseResultNoLease}), nil)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h, now := loneHolder(), time.Now()
			h.wanted = true
			late := h.newAsk(afterLoss)
			h.tries++
			late.open, late.went = h.tries, now.Add(-20*time.Second)
			h.losing = late
			since(t, h, now.Add(-10*time.Second))
			h.wanted = true
			claims(t, h, now.Add(-5*time.Second), native.RoleClaimAnswer{Result: native.RoleClaimResultHeld, HolderEpoch: 9})
			if !h.hasLease() || h.epoch != 9 {
				t.Fatalf("after the claim the role is held %t with epoch %d, want 9", h.hasLease(), h.epoch)
			}
			isAnswered(h, late, late.open, leaseRead(t, native.RoleLeaseRead{Result: native.LeaseResultLease, HolderEpoch: 10, Holder: theirs(second)}), nil)
			if h.hasLease() || h.told != WordLost || h.loser.Session != second {
				t.Errorf("after the first look names epoch 10 the role is held %t, and the host has last heard %q and of %s, want it lost to %s", h.hasLease(), h.told, h.loser.Session, second)
			}
		})
	}
}

func TestAnOlderLookNamesNoOlderHolder(t *testing.T) {
	t.Parallel()
	h, now := loneHolder(), time.Now()
	names := func(asked time.Time, epoch uint64, session string) {
		look := h.newAsk(beside)
		h.tries++
		look.open, look.went = h.tries, asked
		h.looks = append(h.looks, look)
		isAnswered(h, look, look.open, leaseRead(t, native.RoleLeaseRead{Result: native.LeaseResultLease, HolderEpoch: epoch, Holder: &native.RoleLeaseHolder{
			Session: session, ClientInstanceID: "theirs", HolderState: native.HolderLive,
		}}), nil)

	}
	const first, second, third = "01a2a80a-e8ad-7241-9081-1218b905bbb0", "01a2a80a-e8ad-7241-9081-1218b905ccc0", "01a2a80a-e8ad-7241-9081-1218b905ddd0"
	h.wanted = true
	h.lost(&native.RoleLeaseHolder{Session: first, ClientInstanceID: "theirs", HolderState: native.HolderLive})
	for _, look := range []struct {
		age   time.Duration
		epoch uint64
		names string
		want  string
	}{{time.Second, 10, second, second}, {2 * time.Second, 9, first, second}, {3 * time.Second, 11, third, third}, {1500 * time.Millisecond, 10, second, third}} {
		names(now.Add(-look.age), look.epoch, look.names)
		if h.loser.Session != look.want {
			t.Fatalf("after a look of %s ago that names epoch %d the host has heard of %s, want %s", look.age, look.epoch, h.loser.Session, look.want)
		}
	}
}

func TestAHeartbeatReadsBesideARenewalThatWaits(t *testing.T) {
	t.Parallel()
	h, now := loneHolder(), time.Now()
	h.s.ctx = t.Context()
	l, sent := loneLink(h.s)
	h.link = l
	h.wanted, h.held, h.epoch, h.rightsAt = true, true, 7, now.Add(-time.Minute)
	h.known = record{epoch: 7}
	h.claimed(false)
	h.asking = h.nextAsk(now)
	h.asking.open, h.asking.went = 1, now
	h.asking.paused, h.asking.at = true, now.Add(30*time.Minute)
	h.beat()
	h.step()
	if !slices.Equal(*sent, []string{native.RoleCallVerbRead}) {
		t.Errorf("the heartbeat sends %v beside the waiting renewal, want one read", *sent)
	}
	h.disconnected(true)
	h.s.work.Wait()
}

func TestALateLookThatNamesANewEpochEstablishesTheWholeHold(t *testing.T) {
	t.Parallel()
	h, now := loneHolder(), time.Now()
	h.s.cfg.Session, h.s.cfg.ClientInstanceID = loneSession, "process-1"
	h.wanted, h.held, h.owes, h.epoch = true, true, true, 7
	h.known = record{epoch: 7}
	h.superseded(now.Add(-6 * time.Second))
	look := h.newAsk(afterLoss)
	look.open, look.went, look.knew = 1, now.Add(-6*time.Second), 7
	h.losing = look
	h.claimed(false)
	h.lost(nil)
	isAnswered(h, look, 1, leaseRead(t, native.RoleLeaseRead{Result: native.LeaseResultLease, HolderEpoch: 8, Holder: &native.RoleLeaseHolder{
		Session: loneSession, ClientInstanceID: "process-1", HolderState: native.HolderLive,
	}}), nil)

	if !h.hasLease() || h.epoch != 8 {
		t.Errorf("the late look names our epoch 8, but the whole hold is missing: held %t, epoch %d", h.hasLease(), h.epoch)
	}
}

type unsent struct{ Connection }

func (unsent) Send(string, nats.Header, []byte, string) (Pending, error) {
	return nil, errors.New("the connection cannot send")
}

func TestAClaimThatCannotBeSentLeavesNoLookForTheNextConnection(t *testing.T) {
	t.Parallel()
	h, now := loneHolder(), time.Now()
	h.link, _ = loneLink(h.s)
	h.link.conn = unsent{}
	h.claimed(false)
	h.asking = h.nextAsk(now)
	h.send(h.asking, now)
	h.released(native.RoleReleaseModeRelease)
	h.disconnected(true)
	h.connected(&link{s: h.s}, false)
	if c := h.nextAsk(now); c != nil {
		t.Errorf("a %s follows a claim that never left the program", c.verb)
	}
}

func TestTheEndStopsAdvertisingAClaimThatCannotGoOut(t *testing.T) {
	t.Parallel()
	h, now := loneHolder(), time.Now()
	h.link = &link{s: h.s}
	h.claimed(false)
	h.finish(now.Add(time.Second), 2*time.Second)
	h.report(now, nil, false, time.Time{})
	if at := h.currentStatus().NextTry; !at.IsZero() {
		t.Errorf("the end still advertises a claim at %s", at)
	}
}

func TestTheEndDoesNotAdoptALeaseThatWasHandedBack(t *testing.T) {
	t.Parallel()
	h, now := loneHolder(), time.Now()
	h.s.cfg.Session, h.s.cfg.ClientInstanceID = loneSession, "process-1"
	h.wanted = true
	h.ending, h.endSince, h.endUntil = true, now, now.Add(time.Second)
	h.out = []try{{number: 1, went: now}}
	look := h.newAsk(atEnd)
	look.open, look.went = 2, now.Add(time.Millisecond)
	h.looks = []*call{look}
	isAnswered(h, look, 2, leaseRead(t, native.RoleLeaseRead{Result: native.LeaseResultLease, HolderEpoch: 8, Holder: &native.RoleLeaseHolder{
		Session: loneSession, ClientInstanceID: "process-1", HolderState: native.HolderLive, HandedBack: true,
	}}), nil)

	if h.hasLease() {
		t.Error("the ending adopts the epoch that was handed back")
	}
}

func TestAnEndingReceiptFindsItsOwnLeaseWithoutALossTimer(t *testing.T) {
	t.Parallel()
	h, now := loneHolder(), time.Now()
	h.s.cfg.Session, h.s.cfg.ClientInstanceID = loneSession, "process-1"
	h.wanted, h.held, h.owes = true, true, true
	h.newEpoch(7)
	h.known = record{epoch: 7}
	h.ending, h.endSince, h.endUntil = true, now, now.Add(time.Minute)
	h.s.ctx = t.Context()
	h.s.finished, h.s.roles, h.s.allDone = map[*holder]bool{}, map[Role]*holder{h.role: h}, make(chan struct{})
	h.superseded(now.Add(-6 * time.Second))
	h.known = record{epoch: 8}
	h.finds(8, now)
	h.step()
	for word, _, _, _ := h.row.next(); word != nil; word, _, _, _ = h.row.next() {
		if word.Kind == WordLost {
			t.Error("the ending reports a loss after its look found this session's lease")
		}
	}
}

func TestALateLookAfterAnUnnamedLossStartsNoNewWish(t *testing.T) {
	t.Parallel()
	for _, names := range []bool{false, true} {
		h, now := loneHolder(), time.Now()
		h.s.cfg.Session, h.s.cfg.ClientInstanceID = loneSession, "process-1"
		h.wanted, h.held, h.owes = true, true, true
		h.newEpoch(7)
		h.known = record{epoch: 7}
		h.superseded(now.Add(-6 * time.Second))
		look := h.newAsk(afterLoss)
		look.open, look.went, look.knew = 1, now.Add(-6*time.Second), 7
		h.losing = look
		h.lost(nil)
		answer := native.RoleLeaseRead{Result: native.LeaseResultNoLease}
		if names {
			answer = native.RoleLeaseRead{Result: native.LeaseResultLease, HolderEpoch: 8, Holder: &native.RoleLeaseHolder{
				Session: "01a2a80a-e8ad-7241-9081-1218b905bbb0", ClientInstanceID: "other", HolderState: native.HolderLive,
			}}
		}
		isAnswered(h, look, 1, leaseRead(t, answer), nil)
		if h.wanted || h.claimDue || h.told != WordLost || h.loser != (native.RoleLeaseHolder{}) {
			t.Errorf("the late answer names a holder %t: wanted %t, claim due %t, word %s by %+v", names, h.wanted, h.claimDue, h.told, h.loser)
		}
		if n := len(h.row.words); n != 1 {
			t.Errorf("the late answer names a holder %t: %d words wait, want only the original unnamed loss", names, n)
		}
	}
}

func TestALateLookOfAnOlderEpochChangesNoNewHold(t *testing.T) {
	t.Parallel()
	for _, own := range []bool{false, true} {
		h, now := loneHolder(), time.Now()
		h.s.cfg.Session, h.s.cfg.ClientInstanceID = loneSession, "process-1"
		h.wanted, h.held, h.owes = true, true, true
		h.newEpoch(7)
		h.known = record{epoch: 7}
		h.superseded(now.Add(-6 * time.Second))
		look := h.newAsk(afterLoss)
		look.open, look.went, look.knew = 1, now.Add(-6*time.Second), 7
		h.losing = look
		h.lost(nil)
		h.claimed(false)
		holds(h, 9, now)
		who := "01a2a80a-e8ad-7241-9081-1218b905bbb0"
		if own {
			who = loneSession
		}
		isAnswered(h, look, 1, leaseRead(t, native.RoleLeaseRead{Result: native.LeaseResultLease, HolderEpoch: 8, Holder: &native.RoleLeaseHolder{
			Session: who, ClientInstanceID: "process-1", HolderState: native.HolderLive,
		}}), nil)

		if !h.hasLease() || h.epoch != 9 || h.told != WordHeld {
			t.Errorf("the late older lease is ours %t: held %t, epoch %d, word %s", own, h.hasLease(), h.epoch, h.told)
		}
	}
}

func TestALateLookUnderReplacedRightsChangesNoHold(t *testing.T) {
	t.Parallel()
	h, now := loneHolder(), time.Now()
	h.link = &link{s: h.s}
	h.s.cfg.Session, h.s.cfg.ClientInstanceID = loneSession, "process-1"
	h.wanted, h.held, h.owes = true, true, true
	h.newEpoch(9)
	h.known = record{epoch: 9}
	look := h.newAsk(afterLoss)
	look.open, look.went, look.knew = 1, now.Add(-6*time.Second), 7
	h.losing = look
	h.s.changes = 1
	isAnswered(h, look, 1, leaseRead(t, native.RoleLeaseRead{Result: native.LeaseResultLease, HolderEpoch: 10, Holder: &native.RoleLeaseHolder{
		Session: "01a2a80a-e8ad-7241-9081-1218b905bbb0", ClientInstanceID: "other", HolderState: native.HolderLive,
	}}), nil)

	if !h.hasLease() || h.epoch != 9 || h.told != "" {
		t.Errorf("the replaced-rights answer changes the hold: held %t, epoch %d, word %s", h.hasLease(), h.epoch, h.told)
	}
}

func TestANewConnectionPublishedBeforeTheWaitKeepsTheRolesShare(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := loneHolder()
		s := h.s
		s.ctx = t.Context()
		s.allDone, s.back = make(chan struct{}), make(chan struct{}, 1)
		s.ending, s.rolesUntil, s.endsBy = true, time.Now().Add(2*time.Second), time.Now().Add(4*time.Second)
		s.link, _ = loneLink(s)
		begun := time.Now()
		s.waitForAConnection(t.Context())
		if got := time.Since(begun); got != 2*time.Second {
			t.Errorf("the published connection leaves the roles %s, want two seconds before the goodbye", got)
		}
	})
}

func TestANewEpochGetsItsReceiptsBeforeAnOverdueRelease(t *testing.T) {
	t.Parallel()
	h, now := loneHolder(), time.Now()
	h.held, h.owes = true, true
	h.newEpoch(1)
	h.known = record{epoch: 1}
	h.wanted, h.releasing, h.releaseBy = false, true, now.Add(-time.Second)
	h.end(loneContext, 1, nil, now)
	h.known = record{epoch: 2}
	h.giveUp(2, now)
	if c := h.nextAsk(now); c != nil {
		t.Errorf("the new epoch schedules %s before its first receipt has an answer", c.verb)
	}
	if c := h.nextAsk(now.Add(10 * time.Second)); c == nil || c.verb != native.RoleCallVerbRelease || c.epoch != 2 {
		t.Errorf("the new epoch has no bounded release after its receipt wait: %+v", c)
	}
}

func TestAHigherHolderlessEpochEndsTheOldLeaseButKeepsWhatIsOwed(t *testing.T) {
	t.Parallel()
	h, now := loneHolder(), time.Now()
	h.held, h.owes, h.wanted, h.ending = true, true, true, true
	h.newEpoch(1)
	h.known = record{epoch: 1}
	h.out = []try{{number: 2, went: now}}
	h.end(loneContext, 1, nil, now)
	c := h.newAsk(atEnd)
	c.open, c.went, c.knew = 1, now.Add(time.Millisecond), 1
	isAnswered(h, c, 1, leaseRead(t, native.RoleLeaseRead{Result: native.LeaseResultLease, HolderEpoch: 2}), nil)
	if h.hasLease() || !h.known.ended(1) {
		t.Errorf("holderless epoch 2 leaves epoch %d usable with record %+v", h.epoch, h.known)
	}
	if len(h.ends) != 1 || !h.owes {
		t.Error("the holderless epoch drops what is owed")
	}
	for _, call := range h.calls() {
		if call.verb == native.RoleCallVerbReceipt || call.verb == native.RoleCallVerbRelease {
			t.Errorf("a %s remains sendable under the old epoch", call.verb)
		}
	}
}

func TestAnAlreadyOpenReadCannotShortenANewlyNamedPause(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h, now := loneHolder(), time.Now()
		h.ending, h.endSince, h.endUntil = true, now, now.Add(time.Minute)
		h.out = []try{{number: 9, went: now}}
		first, second := h.newAsk(atEnd), h.newAsk(atEnd)
		first.open, first.went = 1, now
		second.open, second.went = 2, now.Add(time.Second)
		h.looks = []*call{first, second}
		time.Sleep(1100 * time.Millisecond)
		isAnswered(h, first, 1, leaseRead(t, native.RoleLeaseRead{Result: native.LeaseResultUnavailable, RetryAfterMs: 60000}), nil)
		until := h.pauses[native.RoleCallVerbRead].until
		time.Sleep(100 * time.Millisecond)
		isAnswered(h, second, 2, leaseRead(t, native.RoleLeaseRead{Result: native.LeaseResultNoLease}), nil)
		if got := h.nextLook(); got.Before(until) {
			t.Errorf("an already-open read shortens the named wait: next %s, named %s", got.Sub(now), until.Sub(now))
		}
	})
}

func TestAnUnansweredEndingLookIsNeverSentTwice(t *testing.T) {
	t.Parallel()
	h, now := loneHolder(), time.Now()
	h.s.ctx = t.Context()
	l, sent := loneLink(h.s)
	h.link = l
	h.ending, h.endSince, h.endUntil = true, now, now.Add(time.Minute)
	h.out = []try{{number: 100, went: now}}
	c := h.newAsk(atEnd)
	h.looks = []*call{c}
	h.send(c, now)
	c.cancel()
	h.s.work.Wait()
	isAnswered(h, c, c.open, nil, ErrNoAnswer)
	h.send(c, now.Add(7*time.Second))
	if !slices.Equal(*sent, []string{native.RoleCallVerbRead}) {
		t.Errorf("the same ending look sends %v after its missing answer, want one read", *sent)
	}
	h.disconnected(true)
	h.s.work.Wait()
}

func TestALateAnswerToAClaimSettlesItUnderThePresentRightsAlone(t *testing.T) {
	t.Parallel()
	h, now := loneHolder(), time.Now()
	h.link = &link{s: h.s}
	h.claimed(false)
	c := h.newClaim(routine)
	c.open, h.asking = 2, c
	h.out = []try{{number: 1, went: now}, {number: 2, went: now.Add(5 * time.Second)}}
	answers := func(a native.RoleClaimAnswer) {
		raw, err := native.EncodeRoleClaimAnswer(a)
		if err != nil {
			t.Fatal(err)
		}
		sent := h.out[0]
		sent.link = h.link
		h.answered(c, sent, raw, nil)
	}
	h.s.changes = 1
	answers(native.RoleClaimAnswer{Result: native.RoleClaimResultHeld, HolderEpoch: 9})
	if got := numbers(h.out); h.held || !slices.Equal(got, []uint64{1, 2}) {
		t.Errorf("after an answer under replaced rights the role is held %t, and the claims %d can win, want no hold and both", h.held, got)
	}
	h.s.changes = 0
	answers(native.RoleClaimAnswer{Result: native.RoleClaimResultUnavailable, RetryAfterMs: 1000})
	if got := numbers(h.out); !slices.Equal(got, []uint64{1, 2}) {
		t.Errorf("after unavailable the claims %d can win, want both", got)
	}
	answers(native.RoleClaimAnswer{Result: native.RoleClaimResultRefused, Reason: native.RoleClaimRefusalHeldByOther})
	if got := numbers(h.out); !slices.Equal(got, []uint64{2}) || !h.wish.open || h.asking != c || len(h.row.words) != 0 {
		t.Errorf("after a late refusal the claims %d can win, the wish is open %t, and the host hears %v, want the repeat to decide", got, h.wish.open, h.row.words)
	}
}

func TestAClaimWithoutAnAnswerIsToldWhileTheNextOneWaits(t *testing.T) {
	t.Parallel()
	h, now := loneHolder(), time.Now()
	h.wanted = true
	h.asking = h.newClaim(routine)
	h.asking.open, h.asking.went, h.asking.at = 1, now.Add(-6*time.Second), now.Add(-time.Second)
	h.losing = h.newAsk(afterLoss)
	h.step()
	if h.lastCall.verb != native.RoleCallVerbClaim || h.lastCall.answer != "none" || h.asking.open != 0 {
		t.Fatalf("the last call is %q, answered %q, and the claim is open %t; want a claim without an answer", h.lastCall.verb, h.lastCall.answer, h.asking.open != 0)
	}
}

func TestALateAnswerFromAConnectionThatIsGoneCountsForNothing(t *testing.T) {
	t.Parallel()
	for _, changes := range []int{0, 1} {
		h, now := loneHolder(), time.Now()
		h.claimed(false)
		c := h.newClaim(routine)
		h.out = []try{{number: 1, went: now, link: &link{s: h.s}}, {number: 2, went: now.Add(5 * time.Second)}}
		h.s.changes = changes
		h.link = &link{s: h.s, change: changes}
		c.open, h.asking = 2, c
		raw, err := native.EncodeRoleClaimAnswer(native.RoleClaimAnswer{Result: native.RoleClaimResultHeld, HolderEpoch: 9})
		if err != nil {
			t.Fatal(err)
		}
		h.answered(c, h.out[0], raw, nil)
		if got := numbers(h.out); h.held || !slices.Equal(got, []uint64{1, 2}) {
			t.Errorf("the rights have changed %d times, and after an answer from the connection before the role is held %t, and the claims %d can win, want no hold and both", changes, h.held, got)
		}
	}
}
