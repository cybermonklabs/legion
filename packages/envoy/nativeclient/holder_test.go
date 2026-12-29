package nativeclient

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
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
			h.row.flow()
			h.row.add(nil, []*entry{{id: "one", order: 2, item: Item{Copy: &Copy{ID: "one"}}}}, false)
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
	one := func() []*entry { return []*entry{{id: "one", order: 2, item: Item{Copy: &Copy{ID: "one"}}}} }
	h.held, h.epoch, h.readWanted = true, 7, true
	h.row.flow()
	h.row.add(nil, one(), false)
	_, started, given, _ := h.row.next()
	h.row.stop()
	h.row.flow()
	if !h.mayRead() {
		t.Error("a new reading waits for a copy of the one before")
	}
	h.row.add(nil, one(), false)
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

func TestARefusalThatIsLate(t *testing.T) {
	t.Parallel()
	other := &native.RoleLeaseHolder{Session: "s3", ClientInstanceID: "p3", HolderState: "live"}
	for name, run := range map[string]struct {
		do     reaction
		before func(h *holder)
		claims bool
		lost   bool
	}{
		"nobody has the role":                       {do: lose, claims: true},
		"nobody has it, and it was pending":         {do: pend, claims: true},
		"another session has it":                    {do: lose, before: func(h *holder) { h.sees(time.Now(), other) }, lost: true},
		"an older look named nobody":                {do: lose, before: func(h *holder) { h.sees(time.Now(), other); h.sees(time.Now().Add(-time.Second), nil) }, lost: true},
		"the host has asked again":                  {do: lose, before: func(h *holder) { h.newWish(wish{open: true}) }},
		"the session has the lease":                 {do: lose, before: func(h *holder) { h.held, h.epoch = true, 8 }},
		"the program ends":                          {do: lose, before: func(h *holder) { h.ending = true }},
		"a look waits for a claim without an epoch": {do: lose, before: func(h *holder) { h.wish.blind = true }, claims: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := loneHolder()
			h.claimed(false)
			c := h.nextAsk(time.Now())
			c.went = time.Now().Add(-3 * time.Second)
			h.sees(time.Now().Add(-2*time.Second), nil)
			if run.before != nil {
				run.before(h)
			}
			h.decided(c, verdict{do: run.do, holder: &native.RoleLeaseHolder{Session: "s2", ClientInstanceID: "p2", HolderState: "live"}})
			if h.claimDue != run.claims || h.wish.blind {
				t.Errorf("one more claim is due %t, want %t; a look for a blind claim waits %t", h.claimDue, run.claims, h.wish.blind)
			}
			if told := h.told == WordLost; told != run.lost || run.lost && h.loser.Session != "s3" || h.told == WordPending {
				t.Errorf("the host hears %q by %q, want a loss %t", h.told, h.loser.Session, run.lost)
			}
		})
	}
}

func TestAnEpochIsOverWhereverTheRoleGoes(t *testing.T) {
	t.Parallel()
	for name, ends := range map[string]func(*holder){
		"another process of the session has the role": func(h *holder) {
			h.decided(&call{verb: native.RoleCallVerbRead, why: beside}, verdict{do: pend})
		},
		"a look before a claim by force finds no lease": func(h *holder) {
			h.claimed(true)
			look := h.nextAsk(time.Now())
			look.knew = h.epoch
			raw, err := native.EncodeRoleLeaseRead(native.RoleLeaseRead{Result: native.LeaseResultNoLease})
			if err != nil {
				panic(err)
			}
			v, err := look.read(raw)
			if err != nil {
				panic(err)
			}
			look.react(v)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := loneHolder()
			h.wanted, h.held, h.owes, h.epoch = true, true, true, 8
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
	h.row.add(nil, []*entry{{id: "one", order: 2, item: Item{Copy: &Copy{ID: "one"}}}}, false)
	if _, started, _, _ := h.row.next(); started == nil {
		t.Fatal("the host gets no message")
	}
	h.forbidden = true
	h.giveUp(9, now)
	if c := h.nextAsk(now); c == nil || c.verb != native.RoleCallVerbRelease || c.epoch != 9 {
		t.Errorf("beside a call that the host has open the next call is %+v, want the release of 9", c)
	}
}

func TestOnlyTheFirstLookThatNamesAnEpochCounts(t *testing.T) {
	t.Parallel()
	h, now := loneHolder(), time.Now()
	h.looked(now, 5)
	h.out = []try{{number: 1, went: now.Add(time.Second)}}
	h.looked(now.Add(2*time.Second), 5)
	if len(h.out) != 1 {
		t.Error("a claim is settled by a look that names an epoch from before it")
	}
	h.looked(now.Add(3*time.Second), 6)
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
			look := h.newAsk(routine)
			look.open, look.went, look.knew, look.at = 1, now, 8, now.Add(time.Minute)
			h.asking = look
			h.end(loneContext, 1, nil, now)
			answer := func() {
				h.answered(look, 1, leaseRead(t, native.RoleLeaseRead{Result: native.LeaseResultLease, HolderEpoch: 9, Holder: &native.RoleLeaseHolder{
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
				if why == beforeForce {
					h.newWish(wish{open: true, force: true})
				}
				look := h.newAsk(why)
				look.open, look.went, look.knew = 1, now, run.knew
				h.asking = look
				h.answered(look, 1, leaseRead(t, run.answer), nil)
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
	h.release(now)
	h.asking = h.newRelease()
	h.asking.open, h.asking.went = 1, now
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
	} {
		h, now := loneHolder(), time.Now()
		h.link = &link{s: h.s}
		h.held, h.epoch, h.claimSent = true, 1, now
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
	h.answered(look, 2, leaseRead(t, native.RoleLeaseRead{Result: native.LeaseResultNoLease}), nil)
	if len(h.out) != 1 {
		t.Error("a claim is settled by an answer that came after the rights had changed")
	}
	h.s.changes = 0
	h.answered(look, 2, leaseRead(t, native.RoleLeaseRead{Result: native.LeaseResultNoLease}), nil)
	if len(h.out) != 0 {
		t.Error("a claim is not settled by an answer under the present rights")
	}
}

func TestAnOlderLookNamesNoHolder(t *testing.T) {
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
		h.answered(claim, 1, raw, nil)
		h.answered(look, 2, leaseRead(t, native.RoleLeaseRead{Result: native.LeaseResultLease, Holder: holder(second), HolderEpoch: 5}), nil)
		if h.told != WordLost || h.loser.Session != third {
			t.Errorf("the session ends %t: the host has heard %s of %s in the end, want the loss to %s", ending, h.told, h.loser.Session, third)
		}
	}
}
