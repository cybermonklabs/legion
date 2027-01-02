package holdermail

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/holdermail/holdermailtest"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	holder = "ses_holder"
	other  = "ses_other"
)

var reviewer = native.HeldRole{Role: "reviewer", Project: "ACME", HolderEpoch: 7}

func newService() *holdermailtest.Service { return holdermailtest.New(holder, 7) }

func bodyOf(id, payload string) string {
	text, err := json.Marshal(contracts.Envelope{
		EventID: id, Source: "agent", SourceEventID: id, SourceSession: other, Topic: contracts.RoleTopicPrefix + "ACME.reviewer",
		DedupeKey: "key-" + id, IssuedAt: 1, PayloadSummary: id, Payload: payload, TraceID: id,
	})
	if err != nil {
		panic(err)
	}
	return string(text)
}

func keep(s *holdermailtest.Service, seq uint64, id, body string) {
	s.Keeps(seq, id, body, contracts.RoleTopicPrefix+"ACME.reviewer")
}

type host struct {
	mu        sync.Mutex
	sessions  map[string][]string
	told      []string
	notStored int
	tooLarge  string
	here      bool
}

func newHost(sessions ...string) *host {
	h := &host{sessions: map[string][]string{}}
	for _, session := range sessions {
		h.sessions[session] = nil
	}
	return h
}

func (h *host) names(projects ...string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.sessions[holder] = projects
}

func callerOf(session string, projects ...string) native.VerifiedDelegatedCaller {
	return native.VerifiedDelegatedCaller{Kind: native.RoleCallerSession, Identity: session, Session: session,
		Scope: native.CanonicalScope{Scope: native.RoleScopeNamed, Projects: append([]string{"ACME"}, projects...), OnBehalfOf: native.RoleUnverified}}
}

func (h *host) Caller(session string) (native.VerifiedDelegatedCaller, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	projects, ours := h.sessions[session]
	return callerOf(session, projects...), ours
}

func (h *host) Store(_ context.Context, m Message) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if m.Copy.Copy == h.tooLarge {
		return fmt.Errorf("%w: a test", ErrTooLarge)
	}
	if h.notStored > 0 {
		h.notStored--
		return errors.New("not stored")
	}
	h.told = append(h.told, fmt.Sprintf("%s %s/%s@%d %s %s", m.Session, m.Held.Project, m.Held.Role, m.Held.HolderEpoch, m.Copy.Copy, m.Item.PayloadSummary))
	return nil
}

func (h *host) TellGap(_ context.Context, session string, held native.HeldRole, at uint64) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.told = append(h.told, fmt.Sprintf("%s %s/%s gap %d", session, held.Project, held.Role, at))
	return nil
}

func (h *host) Refusal(_ string, item contracts.Envelope) string {
	if strings.Contains(item.Payload, "btw") {
		return native.RefuseKindHostRefused
	}
	return ""
}

func (h *host) ServedHere(context.Context, native.HeldRole) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.here
}

func (h *host) serves(here bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.here = here
}

func (h *host) heard() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.told)
}

func stored(epoch uint64, ids ...string) []string {
	var said []string
	for _, id := range ids {
		said = append(said, fmt.Sprintf("%s ACME/reviewer@%d %s %s", holder, epoch, id, id))
	}
	return said
}

func startReader(t *testing.T, service *holdermailtest.Service, h *host) *Reader {
	t.Helper()
	r := New(service, h, Options{Clock: clock.Real(), Logger: slog.New(slog.DiscardHandler)})
	t.Cleanup(r.Stop)
	return r
}

func push(epoch uint64) native.RolePassMail {
	held := reviewer
	held.HolderEpoch = epoch
	return native.RolePassMail{HeldRole: held, Session: holder}
}

func TestAPushBringsEachWaitingMessageToTheHolderOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		service, h, elsewhere := newService(), newHost(holder), newHost(other)
		service.PageSize = 2
		for i, id := range []string{"a", "b", "c"} {
			keep(service, uint64(i+1), id, bodyOf(id, ""))
		}
		r, second := startReader(t, service, h), startReader(t, service, elsewhere)
		for range 2 {
			r.Push(push(7))
			second.Push(push(7))
			synctest.Wait()
		}
		require.Equal(t, stored(7, "a", "b", "c"), h.heard())
		require.Empty(t, elsewhere.heard(), "another listener stores a message of a session that it does not serve")

		keep(service, 4, "d", bodyOf("d", ""))
		r.Push(push(7))
		synctest.Wait()
		require.Equal(t, stored(7, "a", "b", "c", "d"), h.heard())
		require.Equal(t, []uint64{0, 2, 3, 3}, service.Asked(), "a reader goes on from its place")
	})
}

func TestAReadStartsAgainWhenTheRightsOfTheSessionChange(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		service, h := newService(), newHost(holder)
		keep(service, 1, "a", bodyOf("a", ""))
		r := startReader(t, service, h)
		for _, projects := range [][]string{nil, nil, {"OTHER"}} {
			h.names(projects...)
			r.Push(push(7))
			synctest.Wait()
		}
		require.Equal(t, []uint64{0, 1, 0}, service.Asked())
		require.Equal(t, stored(7, "a"), h.heard(), "a copy that is stored and not acknowledged is stored once more")
	})
}

func TestRightsThatChangeDuringAReadSkipNoCopy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		service, h := newService(), newHost(holder)
		service.Hidden = "a"
		keep(service, 1, "a", bodyOf("a", ""))
		r := startReader(t, service, h)
		service.During = func() {
			h.names("OTHER")
			r.Push(push(7))
		}
		r.Push(push(7))
		synctest.Wait()
		require.Equal(t, stored(7, "a"), h.heard(), "a push that comes with other rights skips a copy")
	})
}

func TestANewEpochBringsTheCopiesAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		service, h := newService(), newHost(holder)
		keep(service, 1, "a", bodyOf("a", ""))
		r := startReader(t, service, h)
		r.Push(push(7))
		synctest.Wait()
		service.Does(func() { service.Epoch = 9 })
		r.Push(push(9))
		synctest.Wait()
		r.Push(push(7))
		synctest.Wait()
		r.Push(push(9))
		synctest.Wait()
		require.Equal(t, append(stored(7, "a"), stored(9, "a")...), h.heard())
		require.Equal(t, []uint64{0, 0, 1}, service.Asked(), "a late push of the epoch before costs the holder its place")
	})
}

func TestANewGapIsToldOnceAndReadFromTheStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		service, h := newService(), newHost(holder)
		service.PageSize = 2
		for i, id := range []string{"a", "b", "c", "d", "e"} {
			keep(service, uint64(i+10), id, bodyOf(id, ""))
		}
		r := startReader(t, service, h)
		r.Push(push(7))
		synctest.Wait()
		before := stored(7, "a", "b", "c", "d", "e")
		require.Equal(t, before, h.heard())

		service.Does(func() { service.Copies, service.GapAt = service.Copies[:1], 1000 })
		for i, id := range []string{"x", "y", "z"} {
			keep(service, uint64(i+11), id, bodyOf(id, ""))
		}
		for range 2 {
			r.Push(push(7))
			synctest.Wait()
		}
		gap := holder + " ACME/reviewer gap 1000"
		require.Equal(t, append(append(before, gap), stored(7, "a", "x", "y", "z")...), h.heard(),
			"a copy that the holder's own subject may have lost with the gap is stored there again, and no gap is told twice")
	})
}

func TestACopyIsGivenOutWhileItsHolderHoldsTheRoleAndItStands(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		service, h := newService(), newHost(holder, other)
		service.PageSize = 2
		for i, id := range []string{"a", "b", "c"} {
			keep(service, uint64(i+1), id, bodyOf(id, ""))
		}
		started := startReader(t, service, h)
		started.Push(push(7))
		synctest.Wait()
		fresh := startReader(t, service, h)
		for name, r := range map[string]*Reader{"the reader that stored it": started, "a listener that was started anew": fresh} {
			for _, id := range []string{"c", "a"} {
				require.Equal(t, Give, r.Judge(t.Context(), holder, reviewer, id, 1), "%s: %s", name, id)
			}
			require.Equal(t, PassOver, r.Judge(t.Context(), holder, reviewer, "gone", 1), name)
			before := reviewer
			before.HolderEpoch = 5
			require.Equal(t, PassOver, r.Judge(t.Context(), holder, before, "a", 1), "%s: a copy of an earlier epoch", name)
			require.Equal(t, PassOver, r.Judge(t.Context(), other, reviewer, "a", 1), "%s: a session that lost the role", name)
			require.Equal(t, Wait, r.Judge(t.Context(), "ses_elsewhere", reviewer, "a", 1), "%s: a session that this listener does not know", name)
		}
		service.Does(func() { service.Copies = []native.RoleMailCopy{{Copy: "c", Seq: 1, Body: bodyOf("c", "")}} })
		require.Equal(t, Give, started.Judge(t.Context(), holder, reviewer, "c", 1), "a copy that stands at a lower number than before")
		require.Equal(t, PassOver, started.Judge(t.Context(), holder, reviewer, "a", 1), "a copy that has ended since")
		for name, change := range map[string]func(){
			"the leases were lost": func() { service.Epoch = 0 }, "nobody can say": func() { service.Epoch, service.Unsettled = 7, true },
		} {
			service.Does(change)
			require.Equal(t, Wait, started.Judge(t.Context(), holder, reviewer, "a", 1), name)
		}
	})
}

func TestACopyOfARoleThatTheServiceServesNoMoreIsPassedOverAndStoredAgainIfTheRoleComesBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		service, h := newService(), newHost(holder)
		keep(service, 1, "a", bodyOf("a", ""))
		r := startReader(t, service, h)
		r.Push(push(7))
		synctest.Wait()
		service.Does(func() { service.Unsettled = true })
		require.Equal(t, Wait, r.Judge(t.Context(), holder, reviewer, "a", 1))
		h.serves(true)
		require.Equal(t, Receipted, r.Judge(t.Context(), holder, reviewer, "a", 1))
		asked := len(service.Asked())
		r.Push(push(7))
		time.Sleep(time.Hour)
		require.Len(t, service.Asked(), asked, "the questions about a role that the service serves no more")

		h.serves(false)
		service.Does(func() {
			service.Unsettled, service.Copies = false, []native.RoleMailCopy{{Copy: "a", Seq: 2, Body: bodyOf("a", "")}}
		})
		r.Push(push(7))
		synctest.Wait()
		require.Equal(t, append(stored(7, "a"), stored(7, "a")...), h.heard())
	})
}

func TestACopyWaitsWhileTheRecordOfItsSessionCannotBeRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		service, h := newService(), newHost(holder)
		keep(service, 1, "a", bodyOf("a", ""))
		r := startReader(t, service, h)
		r.Push(push(7))
		synctest.Wait()
		for _, row := range []struct {
			readable bool
			want     Verdict
		}{{true, Give}, {false, Wait}, {true, Give}} {
			h.mu.Lock()
			if delete(h.sessions, holder); row.readable {
				h.sessions[holder] = nil
			}
			h.mu.Unlock()
			require.Equal(t, row.want, r.Judge(t.Context(), holder, reviewer, "a", 1), "the record can be read: %t", row.readable)
		}
	})
}

func TestACopyWhosePlaceIsKnownIsAskedForAlone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		service, h := newService(), newHost(holder)
		for i, id := range []string{"a", "b", "c", "d"} {
			keep(service, uint64(i+1), id, bodyOf(id, ""))
		}
		r := startReader(t, service, h)
		r.Push(push(7))
		synctest.Wait()
		for _, id := range []string{"d", "a"} {
			require.Equal(t, Give, r.Judge(t.Context(), holder, reviewer, id, 1), id)
		}
		require.Equal(t, []int{4, 1, 1}, service.Looked(), "the copies that the read and each of the two questions took")
		service.Does(func() { service.Copies = service.Copies[1:] })
		require.Equal(t, PassOver, r.Judge(t.Context(), holder, reviewer, "a", 1))
		require.Equal(t, []int{4, 1, 1, 1, 3}, service.Looked(), "a copy that is not at its place is looked for in whole pages")
		require.Equal(t, Give, startReader(t, service, h).Judge(t.Context(), holder, reviewer, "d", 1))
		require.Equal(t, []int{4, 1, 1, 1, 3, 3}, service.Looked(), "a listener that knows no place takes whole pages")
	})
}

func TestASilentServiceHoldsNoOtherMessageBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		service, h := newService(), newHost(holder)
		keep(service, 1, "a", bodyOf("a", ""))
		service.Silent = true
		r := startReader(t, service, h)
		began := time.Now()
		for range 20 {
			require.Equal(t, Wait, r.Judge(t.Context(), holder, reviewer, "a", 1))
		}
		require.LessOrEqual(t, time.Since(began), judgeWait, "each message waits for an answer of its own")
		service.Does(func() { service.Silent = false })
		time.Sleep(quietFor)
		require.Equal(t, Give, r.Judge(t.Context(), holder, reviewer, "a", 1))
	})
}

func TestAReceiptIsRepeatedAndTheMessageIsNot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		service, h := newService(), newHost(holder)
		keep(service, 1, "a", bodyOf("a", ""))
		r := startReader(t, service, h)
		r.Push(push(7))
		synctest.Wait()
		service.Does(func() { service.Unsettled = true })
		require.False(t, r.Done(t.Context(), holder, reviewer, "a", 0))
		require.Equal(t, Wait, r.Judge(t.Context(), holder, reviewer, "a", 1))
		service.Does(func() { service.Unsettled = false })
		require.Equal(t, Receipted, r.Judge(t.Context(), holder, reviewer, "a", 1), "a message that the client has acknowledged is given out again")
		require.Equal(t, []string{"a"}, service.Receipts())

		keep(service, 2, "b", bodyOf("b", ""))
		require.True(t, startReader(t, service, h).Done(t.Context(), holder, reviewer, "b", 0), "a listener that was started anew finds the copy's number")
		require.Equal(t, []string{"a", "b"}, service.Receipts())
		service.Does(func() { service.Session = other })
		require.True(t, r.Done(t.Context(), holder, reviewer, "c", 0), "the role has another holder, so nobody waits for this receipt")
	})
}

func TestAReceiptWithoutAnAnswerGoesOutAtTheNextWord(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		service, h := newService(), newHost(holder)
		keep(service, 1, "a", bodyOf("a", ""))
		keep(service, 2, "b", bodyOf("b", ""))
		r := startReader(t, service, h)
		r.Push(push(7))
		synctest.Wait()
		service.Does(func() { service.Unsettled = true })
		require.False(t, r.Done(t.Context(), holder, reviewer, "a", 0))
		service.Does(func() { service.Unsettled = false })
		require.Empty(t, service.Receipts())
		r.Push(push(7))
		synctest.Wait()
		require.Equal(t, []string{"a"}, service.Receipts())
		require.Equal(t, PassOver, r.Judge(t.Context(), holder, reviewer, "a", 1))
		r.Push(push(7))
		synctest.Wait()
		require.Equal(t, []string{"a"}, service.Receipts(), "a receipt that the service has goes out again")
		require.Equal(t, stored(7, "a", "b"), h.heard())
	})
}

func TestAnOwedReceiptArrivesAfterTheSessionHasClaimedTheRoleItself(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		service := newService()
		r := owing(t, service, "a", "b")
		service.Does(func() { service.ClaimedItself, service.Unsettled = true, true })
		r.Push(push(7))
		synctest.Wait()
		service.Does(func() { service.Unsettled, service.Unjudged = false, "a" })
		time.Sleep(mostPause)
		synctest.Wait()
		require.Equal(t, []string{"b"}, service.Receipts())
		service.Does(func() { service.Unjudged = "" })
		time.Sleep(mostPause)
		synctest.Wait()
		require.Equal(t, []string{"b", "a"}, service.Receipts(), "a receipt that the service did not take is forgotten with the role")
		require.Empty(t, service.Copies)
		require.Empty(t, r.boxes, "a role that the session has claimed itself is read on")
	})
}

func owing(t *testing.T, service *holdermailtest.Service, ids ...string) *Reader {
	for i, id := range ids {
		keep(service, uint64(i+1), id, bodyOf(id, ""))
	}
	r := startReader(t, service, newHost(holder))
	r.Push(push(7))
	synctest.Wait()
	service.Does(func() { service.Unsettled = true })
	for _, id := range ids {
		require.False(t, r.Done(t.Context(), holder, reviewer, id, 0))
	}
	service.Does(func() { service.Unsettled = false })
	require.Empty(t, service.Receipts())
	return r
}

func TestAReceiptThatNobodyCanJudgeHoldsNoOtherBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		service := newService()
		r := owing(t, service, "a", "b", "c")
		service.Does(func() { service.Unjudged = "a" })
		r.Push(push(7))
		synctest.Wait()
		require.Equal(t, []string{"b", "c"}, service.Receipts())
		service.Does(func() { service.Unjudged = "" })
		r.Push(push(7))
		synctest.Wait()
		require.Equal(t, []string{"b", "c", "a"}, service.Receipts())
	})
}

func TestASilentServiceIsAskedForOneOwedReceiptInARead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		service := newService()
		r := owing(t, service, "a", "b", "c")
		service.Does(func() { service.Silent = true })
		r.Push(push(7))
		time.Sleep(judgeWait + callWait)
		synctest.Wait()
		require.Equal(t, 2, service.Unanswered(), "the question for one receipt, and the page")
	})
}

func TestARepeatedReceiptNamesThePlaceAtWhichItsCopyStandsNow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		service := newService()
		r := owing(t, service, "a", "b")
		service.Does(func() { service.Copies[0].Seq, service.Copies[1].Seq = 8, 9 })
		r.Push(push(7))
		synctest.Wait()
		require.Empty(t, service.Copies, "a receipt for the old place ends nothing")
		require.Equal(t, []string{"a", "b"}, service.Receipts())
	})
}

func TestARepeatOfAReceiptByTheListenerLooksTheCopyUpAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		service := newService()
		r := owing(t, service, "a")
		service.Does(func() { service.Copies[0].Seq = 8 })
		require.True(t, r.Done(t.Context(), holder, reviewer, "a", 0))
		require.Empty(t, service.Copies, "a receipt for the old place ends nothing")
	})
}

func TestAnEndThatStopsHalfwayIsRepeated(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		service, h := newService(), newHost(holder)
		keep(service, 1, "read", bodyOf("read", ""))
		keep(service, 2, "torn", `{"event_id":`)
		keep(service, 3, "a", bodyOf("a", ""))
		service.Does(func() { service.Halfway = true })
		r := startReader(t, service, h)
		r.Push(push(7))
		synctest.Wait()
		require.False(t, r.Done(t.Context(), holder, reviewer, "read", 0))
		require.Equal(t, stored(7, "read", "a"), h.heard(), "a refusal that is not done holds a later message back")
		service.Does(func() { service.Halfway = false })
		time.Sleep(mostPause)
		synctest.Wait()
		require.Equal(t, []string{"torn " + native.RefuseKindUnreadable}, service.Refusals())
		require.Equal(t, []string{"read"}, service.Receipts())
		require.Len(t, service.Copies, 1, "the end of a copy that no page shows any more is not done")
		asked := len(service.Asked())
		time.Sleep(mostPause)
		synctest.Wait()
		require.Len(t, service.Asked(), asked, "the listener reads on, although it owes nothing")
	})
}

func TestAMessageThatTheHolderCannotTakeEndsAtTheService(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		service, h := newService(), newHost(holder)
		keep(service, 1, "torn", `{"event_id":`)
		keep(service, 2, "later", `{"format":99,"what":"nobody knows"}`)
		keep(service, 3, "mode", bodyOf("mode", `{"delivery":{"mode":"btw"}}`))
		keep(service, 4, "a", bodyOf("a", ""))
		waits := 0
		r := New(service, h, Options{Clock: clock.Real(), Logger: slog.New(slog.DiscardHandler), Waits: func() { waits++ }})
		defer r.Stop()
		for range 2 {
			r.Push(push(7))
			synctest.Wait()
		}
		require.Equal(t, stored(7, "a"), h.heard())
		require.Equal(t, 1, waits, "the message of a later form is counted once")
		require.Equal(t, []string{"torn " + native.RefuseKindUnreadable, "mode " + native.RefuseKindHostRefused}, service.Refusals())
		require.Empty(t, service.Receipts())
		require.Len(t, service.Copies, 2, "the message of a later form stays")
	})
}

func TestAMessageThatFitsNoLogIsRefusedAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		service, h := newService(), newHost(holder)
		h.tooLarge = "large"
		keep(service, 1, "large", bodyOf("large", ""))
		keep(service, 2, "a", bodyOf("a", ""))
		startReader(t, service, h).Push(push(7))
		synctest.Wait()
		require.Equal(t, stored(7, "a"), h.heard())
		require.Equal(t, []string{"large " + native.RefuseKindHostRefused}, service.Refusals())
		require.Empty(t, service.Receipts())
	})
}

func heldBy(session, role string) native.RoleHeldBy {
	held := reviewer
	held.Role = role
	return native.RoleHeldBy{HeldRole: held, Session: session}
}

func TestAListenerThatHearsNoPushAsksWhoHoldsWhat(t *testing.T) {
	for name, c := range map[string]struct {
		hears bool
		every time.Duration
		start []string
		reads int
	}{
		"its subscription stands":       {hears: true},
		"its subscription is not there": {start: []string{"", "1"}, reads: 2},
		"it gets no push at all":        {every: 5 * time.Second, start: []string{"", "1"}, reads: 12},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				service, h := newService(), newHost(holder)
				keep(service, 1, "a", bodyOf("a", ""))
				service.HeldBy = []native.RoleHeldBy{heldBy(other, "writer"), heldBy(holder, "reviewer")}
				r := startReader(t, service, h)
				var hears atomic.Bool
				hears.Store(c.hears)
				r.Watch(hears.Load, c.every)
				synctest.Wait()
				require.Equal(t, c.start, service.Listed())
				if c.hears {
					require.Empty(t, h.heard())
				} else {
					require.Equal(t, stored(7, "a"), h.heard())
				}
				time.Sleep(time.Minute - time.Second)
				synctest.Wait()
				require.Equal(t, c.start, service.Listed(), "the holders are asked more than once a minute")
				time.Sleep(2 * time.Second)
				synctest.Wait()
				require.Equal(t, append(slices.Clone(c.start), c.start...), service.Listed())
				require.GreaterOrEqual(t, len(service.Asked()), c.reads)
				hears.Store(false)
				listed := len(service.Listed())
				time.Sleep(time.Minute + 5*time.Second)
				synctest.Wait()
				require.Greater(t, len(service.Listed()), listed, "a listener whose subscription is gone asks no more")
			})
		})
	}
}

func TestAServiceThatDoesNotSayWhoHoldsWhatIsAskedMoreRarelyAndLoggedOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		service, h := newService(), newHost(holder)
		service.Unsettled = true
		var logged strings.Builder
		r := New(service, h, Options{Clock: clock.Real(), Logger: slog.New(slog.NewTextHandler(&logged, nil))})
		t.Cleanup(r.Stop)
		asked := func(within time.Duration) int {
			before := len(service.Listed())
			time.Sleep(within)
			synctest.Wait()
			return len(service.Listed()) - before
		}
		lines := func() int { return strings.Count(logged.String(), "who holds which role") }
		r.Watch(func() bool { return false }, 0)
		require.Equal(t, 5, asked(76*time.Second), "after 0, 5, 15, 35 and 75 seconds")
		require.Equal(t, 5, asked(5*time.Minute), "then once a minute")
		require.Equal(t, 1, lines())

		r.Reconnected()
		require.Equal(t, 1, asked(lookEvery), "a reconnect asks without the pause")

		service.Does(func() { service.Unsettled = false })
		require.Equal(t, 1, asked(time.Minute))
		service.Does(func() { service.Unsettled = true })
		require.Equal(t, 3, asked(76*time.Second), "after an answer the pause is short again")
		require.Equal(t, 2, lines())
	})
}

func TestAReadIsRepeatedUntilItIsAnswered(t *testing.T) {
	for name, trouble := range map[string]func(*holdermailtest.Service, *host) (end func()){
		"the service says later": func(s *holdermailtest.Service, _ *host) func() {
			s.Unsettled = true
			return func() { s.Does(func() { s.Unsettled = false }) }
		},
		"the service is silent": func(s *holdermailtest.Service, _ *host) func() {
			s.Silent = true
			return func() { s.Does(func() { s.Silent = false }) }
		},
		"the message is not stored": func(_ *holdermailtest.Service, h *host) func() {
			h.notStored = 3
			return func() {}
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				service, h := newService(), newHost(holder)
				keep(service, 1, "a", bodyOf("a", ""))
				end := trouble(service, h)
				r := startReader(t, service, h)
				r.Push(push(7))
				time.Sleep(time.Minute)
				end()
				time.Sleep(2 * mostPause)
				synctest.Wait()
				require.Equal(t, stored(7, "a"), h.heard())
			})
		})
	}
}

func TestAReconnectReadsEachRoleAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		service, h := newService(), newHost(holder)
		r := startReader(t, service, h)
		r.Push(push(7))
		synctest.Wait()
		keep(service, 1, "a", bodyOf("a", ""))
		r.Reconnected()
		synctest.Wait()
		require.Equal(t, stored(7, "a"), h.heard())
	})
}
