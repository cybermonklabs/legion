package nativeclient

import (
	"context"
	"encoding/json"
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

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

type nobody struct{}

func (nobody) Give(context.Context, Item, func(Answer) uint64) error { return nil }
func (nobody) Tell(Word)                                             {}

const (
	loneSession  = "01a2a80a-e8ad-7241-9081-1218b905fdad"
	otherSession = "01a2a80a-e8ad-7241-9081-1218b905bbb0"
	loneProcess  = "process-1"
)

var loneRights = Rights{Context: strings.Repeat("ab", 32)}

func loneHolder() *holder {
	return newHolder(&Session{
		clock: clock.Real(), times: DefaultTimes(), log: slog.New(slog.DiscardHandler),
		cfg: Config{Host: nobody{}, Session: loneSession, ClientInstanceID: loneProcess},
	}, Role{Project: "ACME", Name: "reviewer"})
}

func heldAlone(epoch uint64) *holder {
	h, now := loneHolder(), time.Now()
	h.lease.connects(now)
	h.lease.claim(false, now)
	h.lease.answered(h.lease.sent(h.lease.next(now, leaseMail{}).call, 0, now), leaseAnswer{result: native.RoleClaimResultHeld, epoch: epoch}, now)
	h.readWanted = true
	return h
}

type handCall struct {
	verb   string
	body   []byte
	answer chan []byte
}

func (c *handCall) Answer(ctx context.Context) ([]byte, error) {
	select {
	case raw := <-c.answer:
		return raw, nil
	case <-ctx.Done():
		return nil, ErrNoAnswer
	}
}

type hand struct {
	*holder
	t       *testing.T
	sent    []*handCall
	refuses error
}

func (h *hand) Close() {}

func (h *hand) Send(subject string, _ nats.Header, body []byte, _ string) (Pending, error) {
	if h.refuses != nil {
		return nil, h.refuses
	}
	c := &handCall{verb: strings.Split(subject, ".")[3], body: body, answer: make(chan []byte, 1)}
	h.sent = append(h.sent, c)
	return c, nil
}

func newHand(t *testing.T) *hand {
	h := &hand{holder: loneHolder(), t: t}
	h.s.ctx, h.s.turn, h.s.roles = t.Context(), make(chan struct{}, 1), map[Role]*holder{h.role: h.holder}
	h.s.finished, h.s.allDone = map[*holder]bool{}, make(chan struct{})
	h.connects()
	return h
}

func (h *hand) connects() {
	h.connected(&link{s: h.s, conn: h, rights: loneRights, change: h.s.changes}, time.Time{})
}

func (h *hand) turns() {
	synctest.Wait()
	for _, do := range h.posted() {
		do()
	}
	h.step()
}

func (h *hand) verbs() (all []string) {
	for _, c := range h.sent {
		all = append(all, c.verb)
	}
	return all
}

func (h *hand) goes(verb string) *handCall {
	h.t.Helper()
	h.turns()
	for _, c := range slices.Backward(h.sent) {
		if c.verb == verb {
			return c
		}
	}
	h.t.Fatalf("no %s goes out, only %v", verb, h.verbs())
	return nil
}

func (h *hand) answers(c *handCall, a any) {
	h.t.Helper()
	var raw []byte
	var err error
	switch a := a.(type) {
	case native.RoleClaimAnswer:
		raw, err = native.EncodeRoleClaimAnswer(a)
	case native.RoleLeaseRead:
		raw, err = native.EncodeRoleLeaseRead(a)
	case native.RoleCatchupAnswer:
		raw, err = native.EncodeRoleCatchupAnswer(a)
	case string:
		raw, err = native.EncodeRoleEndAnswer(native.RoleEndAnswer{Result: a})
	}
	if err != nil {
		h.t.Fatal(err)
	}
	c.answer <- raw
	h.turns()
}

func handLease(session string, epoch uint64) native.RoleLeaseRead {
	return native.RoleLeaseRead{Result: native.LeaseResultLease, HolderEpoch: epoch, Holder: &native.RoleLeaseHolder{
		Session: session, ClientInstanceID: loneProcess, HolderState: native.HolderLive,
	}}
}

func handPage(copies ...string) native.RoleCatchupAnswer {
	a := native.RoleCatchupAnswer{Result: native.RoleCatchupResultPage}
	for i, text := range copies {
		a.Next = uint64(i + 1)
		body, _ := json.Marshal(map[string]any{
			"event_id": "e-" + text, "source": "agent", "source_event_id": "s-" + text, "topic": "notifications.role.reviewer", "dedupe_key": "d-" + text,
			"trace_id": "t-" + text, "issued_at": 1798387190, "payload_summary": text, "sender": map[string]string{"session_id": otherSession},
		})
		id := fmt.Sprintf("%064x", a.Next)
		a.Copies = append(a.Copies, native.RoleMailCopy{
			Copy: id, Seq: a.Next, FirstAt: 1, PublicationDigest: id, OriginSubject: "envoy.roles.v1.send.session." + otherSession + ".c1", OriginProject: "ACME", Body: string(body),
		})
	}
	return a
}

func (h *hand) holds(epoch uint64) {
	h.t.Helper()
	h.claimed(false)
	h.answers(h.goes(native.RoleCallVerbClaim), native.RoleClaimAnswer{Result: native.RoleClaimResultHeld, HolderEpoch: epoch})
	if h.lease.epoch() != epoch {
		h.t.Fatalf("the session holds the epoch %d, want %d", h.lease.epoch(), epoch)
	}
}

func (h *hand) gives(copies ...string) (answers []func(Answer)) {
	h.t.Helper()
	h.answers(h.goes(native.RoleCallVerbCatchup), handPage(copies...))
	for range copies {
		word, e, given, _ := h.row.next()
		for word != nil {
			word, e, given, _ = h.row.next()
		}
		if e == nil {
			h.t.Fatal("the host does not get each message of the page")
		}
		h.row.gave(e, given, nil)
		answers = append(answers, func(a Answer) { h.row.answer(e, given, a) })
	}
	return answers
}

func (h *hand) wantSent(when string, want ...string) {
	h.t.Helper()
	h.turns()
	if got := h.verbs(); !slices.Equal(got, want) {
		h.t.Errorf("%s these calls have gone out: %v, want %v", when, got, want)
	}
	h.sent = nil
}

func played(t *testing.T, play func(t *testing.T, h *hand)) {
	synctest.Test(t, func(t *testing.T) { play(t, newHand(t)) })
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

func TestPausesThatAreOverAreForgotten(t *testing.T) {
	t.Parallel()
	h, now := loneHolder(), time.Now()
	for i := range 1000 {
		at := now.Add(time.Duration(i) * time.Second)
		h.pause(fmt.Sprint("receipt ", i), at.Add(3*time.Second), at)
	}
	if n := len(h.pauses); n > 4 {
		t.Errorf("%d pauses are kept, want those that still run", n)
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
			conn := &hand{holder: loneHolder(), t: t}
			l := &link{s: conn.s, conn: conn, rights: loneRights}
			if _, err := l.call(verb, nil); err != nil || !slices.Equal(conn.verbs(), []string{verb}) {
				t.Fatalf("before the end %v go out (%v), want one %s", conn.verbs(), err, verb)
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
			if stays := errors.Is(err, errOver) && len(conn.sent) == 1; stays != (verb == native.RoleCallVerbClaim) {
				t.Errorf("a %s waited to go out while the end began: %v went out (%v)", verb, conn.verbs(), err)
			}
		})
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
		s.link = &link{s: s}
		begun := time.Now()
		s.waitForTheRoles(t.Context())
		if got := time.Since(begun); got != 2*time.Second {
			t.Errorf("the published connection leaves the roles %s, want two seconds before the goodbye", got)
		}
	})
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
			h := heldAlone(7)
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
	h := heldAlone(7)
	one := func() []*entry {
		return []*entry{{id: "one", place: place{seq: 1}, item: Item{Copy: &Copy{ID: "one"}}}}
	}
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

func TestAPageTakenInAfterTheMailStoodStillIsDroppedWithItsConnection(t *testing.T) {
	t.Parallel()
	played(t, func(t *testing.T, h *hand) {
		h.holds(7)
		page := h.goes(native.RoleCallVerbCatchup)
		h.row.stop()
		h.answers(page, handPage("one"))
		h.disconnected(false)
		h.connects()
		h.sent = nil
		h.answers(h.goes(native.RoleCallVerbCatchup), handPage())
		for {
			word, started, _, _ := h.row.next()
			if started != nil {
				t.Errorf("over the new connection the host gets message %q, which only a page of the old one brought", started.id)
			}
			if word == nil {
				return
			}
		}
	})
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
		for _, isNoticed := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, the loop knows of the new rights %t", run.answer.Result, isNoticed), func(t *testing.T) {
				t.Parallel()
				played(t, func(t *testing.T, h *hand) {
					h.holds(7)
					page := h.goes(native.RoleCallVerbCatchup)
					h.s.SetRights(Rights{Context: strings.Repeat("cd", 32)})
					if isNoticed {
						h.turns()
					}
					h.answers(page, run.answer)
					if ended := h.lease.epoch() == 0; ended != run.ends || h.lease.isBarred() {
						t.Errorf("a page of older rights says %s of epoch 7, which is over %t, and the role is not allowed %t, want it over %t and never not allowed", run.answer.Result, ended, h.lease.isBarred(), run.ends)
					}
					if n := len(h.row.entries); n != 0 {
						t.Errorf("a page of older rights brings %d items for the host, want none", n)
					}
				})
			})
		}
	}
}

func TestAReceiptOfOlderRightsEndsNoEpoch(t *testing.T) {
	t.Parallel()
	for _, result := range []string{native.RoleEndResultSuperseded, native.RoleEndResultClaimAgain} {
		t.Run(result, func(t *testing.T) {
			t.Parallel()
			played(t, func(t *testing.T, h *hand) {
				h.holds(7)
				h.gives("one")[0](Handled)
				receipt := h.goes(native.RoleCallVerbReceipt)
				h.s.SetRights(Rights{Context: strings.Repeat("cd", 32)})
				h.answers(receipt, result)
				if h.lease.epoch() != 7 || len(h.ends) != 1 {
					t.Errorf("a receipt of older rights is answered %s, and the session holds the epoch %d and owes %d receipts, want 7 and one", result, h.lease.epoch(), len(h.ends))
				}
			})
		})
	}
}

func TestAReceiptGoesBeforeTheReleaseHoweverLateTheHostIs(t *testing.T) {
	t.Parallel()
	const claim, page, receipt, release = native.RoleCallVerbClaim, native.RoleCallVerbCatchup, native.RoleCallVerbReceipt, native.RoleCallVerbRelease
	t.Run("the host answers between two turns", func(t *testing.T) {
		t.Parallel()
		played(t, func(t *testing.T, h *hand) {
			h.holds(7)
			handles := h.gives("one")[0]
			h.released(false)
			h.wantSent("while the host has the message", claim, page)
			h.takeAnswers(h.now())
			handles(Handled)
			if !h.mail().open {
				t.Error("an answer of the host that is not taken in yet does not hold the release")
			}
			h.answers(h.goes(receipt), native.RoleEndResultDone)
			h.wantSent("once the receipt has its answer", receipt, release)
		})
	})
	for _, isOut := range []bool{false, true} {
		t.Run(fmt.Sprintf("the host answers without a connection, the release has gone before %t", isOut), func(t *testing.T) {
			t.Parallel()
			played(t, func(t *testing.T, h *hand) {
				h.holds(7)
				handles := h.gives("one")[0]
				h.released(false)
				h.sent = nil
				if isOut {
					time.Sleep(h.s.times.End)
					h.wantSent("after the host's time", release)
				}
				h.disconnected(true)
				time.Sleep(time.Minute)
				handles(Handled)
				h.connects()
				h.sent = nil
				if h.goes(receipt); slices.Contains(h.verbs(), release) {
					t.Errorf("on the new connection %v go out, want no release beside the receipt", h.verbs())
				}
				h.sent = nil
				time.Sleep(h.s.times.Repeat)
				h.goes(release)
			})
		})
	}
}

func TestALeaseThatIsFoundAgainGivesTheHostNoMoreTime(t *testing.T) {
	t.Parallel()
	const read, release = native.RoleCallVerbRead, native.RoleCallVerbRelease
	for epoch, from := range map[uint64]time.Duration{7: 0, 8: 6 * time.Second} {
		t.Run(fmt.Sprintf("the look names the epoch %d", epoch), func(t *testing.T) {
			t.Parallel()
			played(t, func(t *testing.T, h *hand) {
				h.holds(7)
				h.gives("one")
				begun := h.now()
				h.released(false)
				time.Sleep(6 * time.Second)
				h.beat()
				h.answers(h.goes(read), handLease(loneSession, epoch))
				h.sent = nil
				time.Sleep(begun.Add(from + h.s.times.End - time.Millisecond).Sub(h.now()))
				if h.turns(); slices.Contains(h.verbs(), release) {
					t.Error("the release goes before the host has had its time")
				}
				time.Sleep(time.Millisecond)
				h.goes(release)
			})
		})
	}
}

func TestTheReceiptsOfADeadEpochLookOnce(t *testing.T) {
	t.Parallel()
	played(t, func(t *testing.T, h *hand) {
		h.holds(8)
		for _, handles := range h.gives("one", "two") {
			handles(Handled)
		}
		h.turns()
		receipts := h.sent[2:]
		if len(receipts) != 2 {
			t.Fatalf("%v have gone out, want two receipts at the end", h.verbs())
		}
		h.sent = nil
		h.answers(receipts[0], native.RoleEndResultSuperseded)
		at := h.lease.known.at
		time.Sleep(time.Second)
		h.answers(receipts[1], native.RoleEndResultSuperseded)
		h.wantSent("after both receipts of the epoch", native.RoleCallVerbRead)
		if !h.lease.known.at.Equal(at) {
			t.Errorf("the second receipt moves the loss to %s, want %s", h.lease.known.at, at)
		}
	})
}

func TestAReceiptGoesOutOnlyBeforeAnotherHolderIsNamed(t *testing.T) {
	t.Parallel()
	for _, isFirst := range []bool{true, false} {
		t.Run(fmt.Sprintf("the receipt goes out first %t", isFirst), func(t *testing.T) {
			t.Parallel()
			played(t, func(t *testing.T, h *hand) {
				h.holds(8)
				handles := h.gives("one")[0]
				time.Sleep(h.s.times.Repeat)
				h.beat()
				look := h.goes(native.RoleCallVerbRead)
				h.sent = nil
				var want []string
				if isFirst {
					handles(Handled)
					h.turns()
					want = []string{native.RoleCallVerbReceipt}
				}
				h.answers(look, handLease(otherSession, 9))
				if !isFirst {
					handles(Handled)
				}
				time.Sleep(h.s.times.Repeat * 2)
				h.wantSent("once another session is named", want...)
				if len(h.ends) != 0 {
					t.Errorf("%d receipts are still owed", len(h.ends))
				}
			})
		})
	}
}

func TestAReadFromBeforeTwoReleasesEndsNoNewerHold(t *testing.T) {
	t.Parallel()
	played(t, func(t *testing.T, h *hand) {
		h.holds(7)
		old := h.goes(native.RoleCallVerbCatchup)
		h.released(false)
		h.claimed(false)
		h.sent = nil
		h.goes(native.RoleCallVerbCatchup)
		h.answers(h.goes(native.RoleCallVerbClaim), native.RoleClaimAnswer{Result: native.RoleClaimResultHeld, HolderEpoch: 7})
		h.released(false)
		h.answers(h.goes(native.RoleCallVerbRelease), native.RoleEndResultDone)
		h.holds(8)
		h.answers(old, native.RoleCatchupAnswer{Result: native.RoleCatchupResultSuperseded})
		if h.lease.epoch() != 8 {
			t.Errorf("after the read from before both releases the session holds the epoch %d, want 8", h.lease.epoch())
		}
	})
}

func TestAHigherEpochWithoutAHolderKeepsWhatIsOwed(t *testing.T) {
	t.Parallel()
	played(t, func(t *testing.T, h *hand) {
		h.holds(1)
		h.gives("one")[0](Handled)
		h.goes(native.RoleCallVerbReceipt)
		h.beat()
		time.Sleep(h.s.times.Repeat)
		h.beat()
		look := h.goes(native.RoleCallVerbRead)
		h.answers(look, native.RoleLeaseRead{Result: native.LeaseResultLease, HolderEpoch: 2})
		h.sent = nil
		time.Sleep(h.s.times.RepeatMost)
		h.turns()
		if h.lease.epoch() != 0 || len(h.ends) != 1 || slices.Contains(h.verbs(), native.RoleCallVerbReceipt) {
			t.Errorf("the session holds the epoch %d, owes %d receipts and sends %v, want no hold, one receipt and no try of it", h.lease.epoch(), len(h.ends), h.verbs())
		}
	})
}

func TestAnAnswerFromBeforeCountsForNothing(t *testing.T) {
	t.Parallel()
	held := func() []byte {
		raw, err := native.EncodeRoleClaimAnswer(native.RoleClaimAnswer{Result: native.RoleClaimResultHeld, HolderEpoch: 9})
		if err != nil {
			panic(err)
		}
		return raw
	}
	for name, before := range map[string]func(h *hand){
		"the rights have changed":                 func(h *hand) { h.s.SetRights(Rights{Context: strings.Repeat("cd", 32)}) },
		"the connection is gone":                  func(h *hand) { h.disconnected(false) },
		"the connection is another one":           func(h *hand) { h.disconnected(false); h.connects() },
		"the connection and the rights are other": func(h *hand) { h.s.SetRights(Rights{}); h.disconnected(false); h.turns(); h.connects() },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			played(t, func(t *testing.T, h *hand) {
				h.claimed(false)
				h.goes(native.RoleCallVerbClaim)
				over := h.link
				before(h)
				h.hears(1, native.RoleCallVerbClaim, over, held(), nil)
				h.turns()
				if h.lease.epoch() != 0 || !h.lease.canStillWin() {
					t.Errorf("the session holds the epoch %d, and the claim can still win %t, want no hold and a claim that is not settled", h.lease.epoch(), h.lease.canStillWin())
				}
			})
		})
	}
}

func TestAClaimThatCannotBeSentLeavesNoLookForTheNextConnection(t *testing.T) {
	t.Parallel()
	played(t, func(t *testing.T, h *hand) {
		h.refuses = errors.New("the connection cannot send")
		h.claimed(false)
		h.turns()
		h.released(false)
		h.disconnected(true)
		h.refuses = nil
		h.connects()
		h.wantSent("after a claim that never left the program")
	})
}

func TestTheEndStopsAdvertisingAClaimThatCannotGoOut(t *testing.T) {
	t.Parallel()
	played(t, func(t *testing.T, h *hand) {
		h.claimed(false)
		h.answers(h.goes(native.RoleCallVerbClaim), native.RoleClaimAnswer{Result: native.RoleClaimResultRefused, Reason: native.RoleClaimRefusalHeldByOther, Holder: &native.RoleLeaseHolder{
			Session: loneSession, ClientInstanceID: "process-0", HolderState: native.HolderLive,
		}})
		if h.currentStatus().NextTry.IsZero() {
			t.Fatal("a pending role names no next claim")
		}
		h.finish(h.now().Add(time.Second), 2*time.Second)
		h.turns()
		if at := h.currentStatus().NextTry; !at.IsZero() {
			t.Errorf("the end still advertises a claim at %s", at)
		}
	})
}

func TestTheSilenceOfAClaimIsThatOfTheWishItIsFor(t *testing.T) {
	t.Parallel()
	const claim, read = native.RoleCallVerbClaim, native.RoleCallVerbRead
	refuses := errors.New("the connection cannot send")
	for name, run := range map[string]struct {
		play  func(h *hand)
		since time.Duration
		named bool
	}{
		"a claim by force waits behind the named wait of a claim": {func(h *hand) {
			h.claimed(false)
			h.answers(h.goes(claim), native.RoleClaimAnswer{Result: native.RoleClaimResultUnavailable, RetryAfterMs: 30 * 60_000})
			time.Sleep(time.Minute)
			h.claimed(true)
			h.answers(h.goes(read), handLease(otherSession, 5))
		}, 0, true},
		"a claim that could not be sent was for a wish that is given up": {func(h *hand) {
			h.refuses = refuses
			h.claimed(false)
			h.turns()
			h.released(false)
			h.turns()
			h.refuses = nil
			time.Sleep(5 * time.Minute)
			h.claimed(false)
			h.turns()
		}, 5 * time.Minute, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			played(t, func(t *testing.T, h *hand) {
				begun := h.now()
				run.play(h)
				w := h.longest(h.now(), time.Time{})
				if w.verb != claim || w.since.Sub(begun) != run.since || w.isNamed != run.named {
					t.Errorf("the role waits for %q since %s, a wait that the service named %t, want a claim since %s and %t", w.verb, w.since.Sub(begun), w.isNamed, run.since, run.named)
				}
			})
		})
	}
}

func TestCase_E3_ASecondReleaseWaitsForTheOpenCall(t *testing.T) {
	t.Parallel()
	const claim, release = native.RoleCallVerbClaim, native.RoleCallVerbRelease
	played(t, func(t *testing.T, h *hand) {
		h.holds(7)
		h.goes(native.RoleCallVerbCatchup)
		h.released(false)
		first := h.goes(release)
		raw, err := native.EncodeRoleEndAnswer(native.RoleEndAnswer{Result: native.RoleEndResultUnavailable, RetryAfterMs: 1000})
		if err != nil {
			t.Fatal(err)
		}
		first.answer <- raw
		h.turns()
		h.sent = nil
		h.claimed(false)
		h.answers(h.goes(claim), native.RoleClaimAnswer{Result: native.RoleClaimResultHeld, HolderEpoch: 7})
		handles := h.gives("one")[0]
		time.Sleep(time.Minute)
		h.sent = nil
		h.released(false)
		if h.turns(); slices.Contains(h.verbs(), release) {
			t.Error("the second release goes past the message that the host has open")
		}
		handles(Handled)
		h.answers(h.goes(native.RoleCallVerbReceipt), native.RoleEndResultDone)
		h.goes(release)
	})
}

func TestCase_E3_ALateEpochIsReleasedThoughAReceiptIsOwed(t *testing.T) {
	t.Parallel()
	const claim, read, release = native.RoleCallVerbClaim, native.RoleCallVerbRead, native.RoleCallVerbRelease
	for _, isAnswered := range []bool{false, true} {
		t.Run(fmt.Sprintf("the receipt is answered %t", isAnswered), func(t *testing.T) {
			t.Parallel()
			played(t, func(t *testing.T, h *hand) {
				h.holds(1)
				h.gives("one")[0](Handled)
				h.answers(h.goes(native.RoleCallVerbReceipt), native.RoleEndResultClaimAgain)
				h.goes(claim)
				h.beat()
				time.Sleep(h.s.times.Repeat)
				h.beat()
				h.answers(h.goes(read), native.RoleLeaseRead{Result: native.LeaseResultLease, HolderEpoch: 2})
				time.Sleep(h.s.times.Repeat)
				h.beat()
				h.sent = nil
				h.answers(h.goes(read), handLease(loneSession, 3))
				learned := h.now()
				receipt := h.goes(native.RoleCallVerbReceipt)
				if slices.Contains(h.verbs(), release) {
					t.Fatal("the release goes beside the receipt")
				}
				if isAnswered {
					h.answers(receipt, native.RoleEndResultDone)
				} else {
					time.Sleep(learned.Add(h.s.times.End).Sub(h.now()))
				}
				h.goes(release)
			})
		})
	}
}

func TestCase_E3_TheTimeOfAnOldReleaseEndsNoLaterWait(t *testing.T) {
	t.Parallel()
	const claim, receipt, read, release = native.RoleCallVerbClaim, native.RoleCallVerbReceipt, native.RoleCallVerbRead, native.RoleCallVerbRelease
	played(t, func(t *testing.T, h *hand) {
		h.holds(1)
		handled := h.gives("one")[0]
		h.claimed(false)
		h.goes(claim)
		h.released(false)
		handled(Handled)
		h.answers(h.goes(receipt), native.RoleEndResultSuperseded)
		time.Sleep(h.s.times.End + h.s.times.Repeat)
		h.beat()
		h.goes(read)
		time.Sleep(h.s.times.RepeatMost)
		h.sent = nil
		h.answers(h.goes(read), handLease(loneSession, 2))
		learned := h.now()
		h.goes(receipt)
		time.Sleep(h.s.times.End - time.Millisecond)
		if h.turns(); slices.Contains(h.verbs(), release) {
			t.Fatalf("the release goes less than %s after the epoch was learned, and its receipt has no answer", h.s.times.End)
		}
		time.Sleep(learned.Add(h.s.times.End).Sub(h.now()))
		h.goes(release)
	})
}

func TestCase_A2_NoEventComesWhileAWishWaits(t *testing.T) {
	t.Parallel()
	const claim, read = native.RoleCallVerbClaim, native.RoleCallVerbRead
	refused := func(process string) native.RoleClaimAnswer {
		return native.RoleClaimAnswer{Result: native.RoleClaimResultRefused, Reason: native.RoleClaimRefusalHeldByOther, Holder: &native.RoleLeaseHolder{
			Session: loneSession, ClientInstanceID: process, HolderState: native.HolderLive,
		}}
	}
	for name, waits := range map[string]func(h *hand){
		"the look before a claim by force is told to wait": func(h *hand) {
			h.claimed(false)
			h.answers(h.goes(claim), refused("process-0"))
			h.claimed(true)
			h.answers(h.goes(read), native.RoleLeaseRead{Result: native.LeaseResultLease, HolderEpoch: 1})
			again := h.goes(claim)
			time.Sleep(time.Second)
			h.claimed(true)
			h.answers(again, refused(loneProcess))
			h.answers(h.goes(read), native.RoleLeaseRead{Result: native.LeaseResultUnavailable, RetryAfterMs: 30 * 60_000})
		},
		"a claim by force that names no epoch waits behind the claim before it": func(h *hand) {
			h.claimed(false)
			h.answers(h.goes(claim), native.RoleClaimAnswer{Result: native.RoleClaimResultUnavailable, RetryAfterMs: 30 * 60_000})
			h.claimed(true)
			h.answers(h.goes(read), native.RoleLeaseRead{Result: native.LeaseResultNoLease})
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			played(t, func(t *testing.T, h *hand) {
				waits(h)
				asked := h.now()
				for h.now().Sub(asked) <= h.s.times.Still {
					next := h.step()
					if next.IsZero() || next.Sub(asked) > h.s.times.Still+time.Second {
						break
					}
					time.Sleep(next.Sub(h.now()))
				}
				if !h.still.service || !h.still.answered {
					t.Errorf("no event comes, and after two minutes the host has not heard that the role stands still: %+v", h.currentStatus())
				}
			})
		})
	}
}
