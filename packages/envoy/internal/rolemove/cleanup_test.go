package rolemove_test

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/rolemove"
	"github.com/sjawhar/envoy/internal/rolemovetest"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/rolelease"
)

var senders = map[string]rolelease.Sender{
	"session":               {Kind: rolelease.CallerSession, Session: sender},
	"daemon":                {Kind: rolelease.CallerDaemon, Principal: "daemon@example.com"},
	"Dispatch":              {Kind: rolelease.CallerDispatch, Principal: "dispatch@example.com"},
	"operator":              {Kind: rolelease.CallerOperator, Principal: "one@example.com"},
	"other operator":        {Kind: rolelease.CallerOperator, Principal: "two@example.com"},
	"operator of a session": {Kind: rolelease.CallerOperator, Principal: "one@example.com", Session: sender},
	"nobody":                {Kind: rolelease.CallerUnnamed},
	"unnamed person":        {Kind: rolelease.CallerUnnamed, Principal: "three@example.com"},
	"unnamed session":       {Kind: rolelease.CallerUnnamed, Session: sessionB},
}

// fromEachSender is a stage where a message of each sender waits. The role service tells them apart under one id. The log
// keeps less of a sender, so there each has an id of its own.
func fromEachSender(t *testing.T, from rolelease.Side) *stage {
	t.Helper()
	s := served(t, from, 0)
	to := s.w.Side(from)
	for name, by := range senders {
		id := "one id"
		if from == rolelease.SideListener {
			id = name
		}
		s.now = s.now.Add(time.Millisecond)
		if r := to.Send(rolemovetest.NewMessageFrom(by, builder, id, s.now), to.Cutoff(to.MailStore(builder)).Revision); r.State != rolemove.WriteDone {
			t.Fatalf("%s: %+v", name, r)
		}
	}
	return s
}

// quietly takes a mover to its end without an alarm.
func (s *stage) quietly(r *runner) {
	s.t.Helper()
	for ended := false; !ended; {
		if ended = s.step(r); r.last.Alarm {
			s.fail("an alarm: %s", r.last.Cause)
			return
		}
	}
	if r.last.End != rolemove.EndDone {
		s.fail("the mover ended with %q: %s", r.last.End, r.last.Cause)
	}
}

func (s *stage) hasOfEachSender(side rolelease.Side) {
	s.t.Helper()
	if got := s.waiting(side); len(got) != len(senders) {
		s.fail("at the %s wait %d messages of %d senders: %v", side, len(got), len(senders), got)
	}
}

func TestEachSendersMessageMovesOnceInBothDirections(t *testing.T) {
	t.Parallel()
	for _, from := range sides {
		for _, restarts := range []bool{false, true} {
			t.Run(fmt.Sprintf("from the %s, with a restart: %v", from, restarts), func(t *testing.T) {
				t.Parallel()
				s := fromEachSender(t, from)
				for _, to := range []rolelease.Side{other(from), from, other(from)} {
					if restarts {
						s.until(s.start(to), atStep(rolemove.StepClean))
					}
					s.quietly(s.start(to))
					s.hasOfEachSender(to)
				}
			})
		}
	}
}

func TestTheCopiesOfEachSenderOutliveTwoRecords(t *testing.T) {
	t.Parallel()
	for _, at := range sides {
		for _, to := range sides {
			s := fromEachSender(t, other(at))
			s.quietly(s.start(at))
			s.differ(at)
			if d := s.runs(s.start(to)); d.End != rolemove.EndDone {
				s.fail("to the %s: %q, %s", to, d.End, d.Cause)
			}
			s.hasOfEachSender(to)
		}
	}
}

// readsOne has the holder read the copy of m2 on the new side. The role service can have taken that copy away since.
func (s *stage) readsOne(side rolelease.Side, isGone bool) {
	s.check()
	s.give(side)
	s.confirm(s.mail[1])
	if isGone {
		s.finishEnds(rolelease.SideService)
	}
}

func TestACopyThatWasReadAlreadyIsNoLateMessage(t *testing.T) {
	t.Parallel()
	for _, from := range sides {
		for _, isGone := range []bool{false, true} {
			s := served(t, from, 2)
			r := s.start(other(from))
			s.until(r, atStep(rolemove.StepClean))
			s.readsOne(other(from), isGone)
			s.quietly(r)
			s.finishEnds(rolelease.SideService)
			s.has(other(from), "m3")
			if left := s.w.Service.Mail(); from == rolelease.SideService && len(left) > 0 {
				s.fail("at the service lie %v", left)
			}
		}
	}
}

// TestTheCleanUpAsksAlsoForTheCopy has the sender's own m3 at the service. Its leader shows that one at first and then lacks
// it, so the mover asks about it and copies m3 later. The holder reads the copy, and the service knows its end under the id
// of the copy alone.
func TestTheCleanUpAsksAlsoForTheCopy(t *testing.T) {
	t.Parallel()
	s := served(t, rolelease.SideListener, 2)
	s.put(rolelease.SideService, builder, "m3")
	isCopy := func(e rolemove.Message) bool { return e.ID == "m3" && e.Record.Move > 0 }
	r := s.start(rolelease.SideService)
	s.until(r, writes(rolemove.ActionHolder))
	s.w.Service.Lacks = func(e rolemove.Message) bool { return e.ID == "m3" && !isCopy(e) }
	s.until(r, atStep(rolemove.StepClean))
	if !slices.ContainsFunc(s.w.Service.Mail(), isCopy) {
		s.fail("m3 was not copied")
	}
	s.w.Service.Take(isCopy)
	s.quietly(r)
	if slices.ContainsFunc(s.w.Service.Mail(), isCopy) {
		s.fail("m3 comes once more")
	}
}

// TestACopyThatWasReadComesNotAgainAfterARestart has a mover that is killed at each write after the opening. The next start
// has another key, so it cannot ask the role service about the copies of the one before.
func TestACopyThatWasReadComesNotAgainAfterARestart(t *testing.T) {
	t.Parallel()
	for _, from := range sides {
		for _, isGone := range []bool{false, true} {
			for i := 0; ; i++ {
				s := served(t, from, 2)
				r := s.start(other(from))
				s.until(r, atStep(rolemove.StepClean))
				s.readsOne(other(from), isGone)
				writes := r.sent
				for !(r.waits && r.sent == writes+i) && !s.step(r) {
				}
				if !r.waits {
					if i < 2 {
						s.fail("there are %d writes after the opening", i)
					}
					break
				}
				s.quietly(s.start(other(from)))
				s.finishEnds(rolelease.SideService)
				s.has(other(from), "m3")
				s.quietly(s.start(from))
				s.has(from, "m3")
				if s.failed {
					return
				}
			}
		}
	}
}

// TestAMessageThatIsHiddenAfterItsCopyIsNotLost has a leader that lacks a message from the stop on, once its copy stands.
// That copy counts as void then, so the late one needs an id of its own. In the mailboxes the second look finds it too.
func TestAMessageThatIsHiddenAfterItsCopyIsNotLost(t *testing.T) {
	t.Parallel()
	hasAll := func(s *stage, side rolelease.Side) {
		if got := s.waiting(side); len(got) != manyUnread+1 || !slices.Contains(got, "hidden") {
			s.fail("at the %s wait %v", side, got)
		}
	}
	for from, steps := range map[rolelease.Side][]rolemove.Step{
		rolelease.SideListener: {rolemove.StepClean},
		rolelease.SideService:  {rolemove.StepClean, rolemove.StepLook},
	} {
		for _, step := range steps {
			for _, later := range []time.Duration{0, 3 * time.Minute} {
				s := served(t, from, manyUnread)
				s.put(from, builder, "hidden")
				r := s.start(other(from))
				s.until(r, record(roles.GroupMoving))
				if got := s.w.Side(other(from)).Mail(); !slices.ContainsFunc(got, isID("hidden")) {
					s.fail("before the stop %v lie at the %s", got, other(from))
				}
				s.w.Side(from).Lacks = isID("hidden")
				s.until(r, atStep(step))
				s.w.Side(from).Lacks = nil
				s.now = s.now.Add(later)
				if !s.alarms(r) || r.last.End != rolemove.EndDone {
					s.fail("from the %s, without an alarm: %q, %s", from, r.last.End, r.last.Cause)
				}
				hasAll(s, other(from))
				s.quietly(s.start(from))
				hasAll(s, from)
			}
		}
	}
}

// TestAnOldCopyStaysWhereNobodyElseHasItsMessage has a copy at the service that no server showed during the whole way back.
// The mover does not ask for its deletion, which a leader without its file would refuse and another server carry out.
func TestAnOldCopyStaysWhereNobodyElseHasItsMessage(t *testing.T) {
	t.Parallel()
	s := served(t, rolelease.SideListener, 1)
	s.put(rolelease.SideListener, builder, "hidden")
	s.quietly(s.start(rolelease.SideService))
	s.w.Service.Lacks = isID("hidden")
	s.quietly(s.start(rolelease.SideListener))
	s.w.Service.Lacks, s.w.Service.Loses = nil, isID("hidden")
	s.has(rolelease.SideListener, "m2")
	r := s.start(rolelease.SideService)
	if !s.alarms(r) || r.last.End != rolemove.EndDone {
		s.fail("without an alarm: %q, %s", r.last.End, r.last.Cause)
	}
	s.has(rolelease.SideService, "hidden", "m2")
	s.w.Service.Loses = nil
	s.quietly(s.start(rolelease.SideListener))
	s.has(rolelease.SideListener, "hidden", "m2")
}

// TestAnOldCopyStaysUntilItsSenderHasHeardOfItsEnd has such a copy whose end the service has noted. Nobody else knows the
// message, and only the service can still tell.
func TestAnOldCopyStaysUntilItsSenderHasHeardOfItsEnd(t *testing.T) {
	t.Parallel()
	s := served(t, rolelease.SideListener, 1)
	s.put(rolelease.SideListener, builder, "hidden")
	s.quietly(s.start(rolelease.SideService))
	s.w.Service.Lacks = isID("hidden")
	s.quietly(s.start(rolelease.SideListener))
	s.w.Service.Lacks = nil
	s.w.Service.Change(isID("hidden"), func(e *rolemove.Message, _ uint64) { e.Outcome = outcome(*e, rolelease.EndExpired, s.now) })
	s.quietly(s.start(rolelease.SideService))
	s.finishEnds(rolelease.SideService)
	s.has(rolelease.SideService, "m2")
	if told := s.w.Listener.Told(); len(told) != 1 {
		s.fail("the senders hear %v", told)
	}
}

// TestTheCopyOfAFailedTryStaysWhereNobodyElseHasItsMessage has a leader of the log that lacks a message from the second try
// on. It can show the message again in the clean-up.
func TestTheCopyOfAFailedTryStaysWhereNobodyElseHasItsMessage(t *testing.T) {
	t.Parallel()
	for _, comesBack := range []bool{false, true} {
		s := served(t, rolelease.SideListener, 1)
		s.put(rolelease.SideListener, builder, "hidden")
		s.until(s.start(rolelease.SideService), writes(rolemove.ActionHolder))
		s.w.Listener.Lacks = isID("hidden")
		r := s.start(rolelease.SideService)
		s.until(r, atStep(rolemove.StepClean))
		if comesBack {
			s.w.Listener.Lacks = nil
		}
		s.ends(r, rolemove.EndDone)
		s.has(rolelease.SideService, "hidden", "m2")
		if got := s.waiting(rolelease.SideService); len(got) != 2 {
			s.fail("at the service wait %v", got)
		}
	}
}

// TestACopyThatThePlaceCoversIsNoCopyInTheSecondLook has a try of the way back that was given up after its copies. In the
// next one a leader shows the message in the second look only. Nobody gets the old copy, since the place covers it.
func TestACopyThatThePlaceCoversIsNoCopyInTheSecondLook(t *testing.T) {
	t.Parallel()
	for _, showsDone := range []bool{false, true} {
		s := served(t, rolelease.SideService, 1)
		s.w.Listener.ShowsDone = showsDone
		s.put(rolelease.SideService, builder, "hidden")
		s.until(s.start(rolelease.SideListener), writes(rolemove.ActionHolder))
		if got := s.w.Listener.Mail(); !slices.ContainsFunc(got, isID("hidden")) {
			s.fail("the first try has copied %v", got)
		}
		s.w.Service.Lacks = isID("hidden")
		r := s.start(rolelease.SideListener)
		s.until(r, looksOnceMore)
		s.w.Service.Lacks = nil
		if !s.alarms(r) || r.last.End != rolemove.EndDone {
			s.fail("without an alarm: %q, %s", r.last.End, r.last.Cause)
		}
		if got := s.waiting(rolelease.SideListener); !slices.Equal(got, []string{"m2", "hidden"}) {
			s.fail("at the listener wait %v", got)
		}
		if left := s.w.Service.Mail(); len(left) != 0 {
			s.fail("at the service lie %v", left)
		}
	}
}

// TestWhatThePlaceCoversIsNotCarriedAgain has a message that came back to the listener and was read there. The log still
// has it from before, unread.
func TestWhatThePlaceCoversIsNotCarriedAgain(t *testing.T) {
	t.Parallel()
	for _, showsDone := range []bool{false, true} {
		s := served(t, rolelease.SideListener, 2)
		s.w.Listener.ShowsDone = showsDone
		s.ends(s.start(rolelease.SideService), rolemove.EndDone)
		s.ends(s.start(rolelease.SideListener), rolemove.EndDone)
		s.readsOne(rolelease.SideListener, false)
		s.ends(s.start(rolelease.SideService), rolemove.EndDone)
		s.has(rolelease.SideService, "m3")
	}
}

// TestAnOldCopyGoesOnceItsMessageWasRead has a mover that ended after its copies. The next one finds m2 read at the
// listener, and m3 there.
func TestAnOldCopyGoesOnceItsMessageWasRead(t *testing.T) {
	t.Parallel()
	s := served(t, rolelease.SideListener, 2)
	s.until(s.start(rolelease.SideService), writes(rolemove.ActionHolder))
	if got := s.w.Service.Mail(); len(got) != 2 {
		s.fail("the first mover has copied %v", got)
	}
	s.readsOne(rolelease.SideListener, false)
	s.quietly(s.start(rolelease.SideService))
	s.has(rolelease.SideService, "m3")
	if got := s.w.Service.Mail(); len(got) != 1 {
		s.fail("at the service lie %v", got)
	}
}

// TestAMessageOfASenderAtTheServiceStays has one that a sender stored there before the service served.
func TestAMessageOfASenderAtTheServiceStays(t *testing.T) {
	t.Parallel()
	s := served(t, rolelease.SideListener, 1)
	s.put(rolelease.SideService, builder, "there")
	s.quietly(s.start(rolelease.SideService))
	s.has(rolelease.SideService, "m2", "there")
}

// TestAHolderWhoseLeaseIsHiddenKeepsTheRole has a leader that lacks the lease of a role once its holder was copied.
func TestAHolderWhoseLeaseIsHiddenKeepsTheRole(t *testing.T) {
	t.Parallel()
	s := served(t, rolelease.SideService, 1)
	r := s.start(rolelease.SideListener)
	s.until(r, record(roles.GroupMoving))
	hides := &hidesHolders{Side: r.Service}
	r.Service = hides
	s.ends(r, rolemove.EndBlocked, "has no record of the role "+builder.Key())
	s.stays(rolelease.SideService)
	s.ends(s.start(rolelease.SideListener), rolemove.EndDone)
	if h, _ := s.w.Listener.Holder(builder); holderOf(h) != sessionA {
		s.fail("%q holds the role at the listener", holderOf(h))
	}
}

type hidesHolders struct{ rolemove.Side }

func (h *hidesHolders) Read(ctx context.Context, request rolemove.ReadRequest) rolemove.SideRead {
	read := h.Side.Read(ctx, request)
	read.Holders = nil
	return read
}

// lacksInTheStop is a move that has opened the other side, from a stage whose leader lacked the message "hidden" until
// then. The positions that the move has read up to cover it.
func lacksInTheStop(t *testing.T, from rolelease.Side) (*stage, *runner) {
	t.Helper()
	s := served(t, from, 1)
	s.put(from, builder, "hidden")
	s.w.Side(from).Lacks = isID("hidden")
	r := s.start(other(from))
	s.until(r, atStep(rolemove.StepClean))
	s.w.Side(from).Lacks = nil
	return s, r
}

func (s *stage) alarms(r *runner) bool {
	alarm := false
	for ended := false; !ended; alarm = alarm || r.last.Alarm {
		ended = s.step(r)
	}
	return alarm
}

func TestTheCleanUpCarriesWhatTheLeaderLackedInTheStop(t *testing.T) {
	t.Parallel()
	for _, from := range sides {
		for _, restarts := range []bool{false, true} {
			if restarts && from == rolelease.SideListener {
				continue
			}
			s, r := lacksInTheStop(t, from)
			if restarts {
				r = s.start(other(from))
			}
			if !s.alarms(r) || r.last.End != rolemove.EndDone {
				s.fail("from the %s, without an alarm: %q, %s", from, r.last.End, r.last.Cause)
			}
			s.has(other(from), "hidden", "m2")
			if left := s.w.Service.Mail(); from == rolelease.SideService && len(left) > 0 {
				s.fail("at the service lie %v", left)
			}
		}
	}
}

// TestACopyOfTheCleanUpComesBeforeTheDeletes has a copy that gets no answer. Until it stands, its message stays.
func TestACopyOfTheCleanUpComesBeforeTheDeletes(t *testing.T) {
	t.Parallel()
	for _, from := range sides {
		for name, fate := range fates {
			s, r := lacksInTheStop(t, from)
			s.w.Listener.SetLane(rolemove.Lane{Role: builder, Subject: "a lane", Through: 1})
			s.until(r, writes(rolemove.ActionCopy))
			s.fate(fate)
			s.act(r)
			s.w.Fate = nil
			for !s.step(r) {
				stands := len(s.waiting(other(from))) == 2
				isLeft := len(s.w.Service.Mail()) > 0
				if from == rolelease.SideListener {
					isLeft = s.w.Listener.Lane("a lane").Through == 1
				}
				if !stands && !isLeft {
					s.fail("from the %s, the copy %s: the message goes before its copy stands", from, name)
				}
			}
			for s.w.Late() > 0 {
				s.w.Land(0)
			}
			s.has(other(from), "hidden", "m2")
		}
	}
}

// TestACopyOfTheCleanUpIsWrittenOnce has a holder that reads the copy at once, and a service that cannot say so. The write
// after the copy gets no answer, so the mover reads both sides again.
func TestACopyOfTheCleanUpIsWrittenOnce(t *testing.T) {
	t.Parallel()
	s, r := lacksInTheStop(t, rolelease.SideListener)
	s.w.Listener.SetLane(rolemove.Lane{Role: builder, Subject: "a lane", Through: 1})
	r.Service = &hidesEnds{Side: r.Service}
	s.until(r, writes(rolemove.ActionCopy))
	s.act(r)
	s.w.Service.Take(isID("hidden"))
	s.until(r, writes(rolemove.ActionLane))
	s.fate(rolemovetest.Lost)
	s.act(r)
	s.w.Fate = nil
	s.ends(r, rolemove.EndDone)
	s.has(rolelease.SideService, "m2")
}

type hidesEnds struct{ rolemove.Side }

func (h *hidesEnds) Read(ctx context.Context, request rolemove.ReadRequest) rolemove.SideRead {
	read := h.Side.Read(ctx, request)
	read.Ended = nil
	return read
}

// countsDeletes counts how often a mover asks for the deletion of each copy.
type countsDeletes struct {
	rolemove.Side
	asked map[string]int
}

func (c countsDeletes) Delete(ctx context.Context, write rolemove.MailDelete) rolemove.WriteResult {
	if !strings.HasPrefix(write.Subject, "cutoff.") {
		c.asked[write.Subject]++
	}
	return c.Side.Delete(ctx, write)
}

// TestACopyThatCannotBeDeletedHoldsNoMoveUp has such a message in the clean-up and one in the second look. Senders stored
// both at the service, so a later move there finds them unread and copies neither.
func TestACopyThatCannotBeDeletedHoldsNoMoveUp(t *testing.T) {
	t.Parallel()
	s := served(t, rolelease.SideService, 2)
	s.w.Service.Keeps = func(e rolemove.Message) bool { return e.ID == "m2" || e.ID == "late" }
	r := s.start(rolelease.SideListener)
	counts := countsDeletes{Side: r.Service, asked: map[string]int{}}
	r.Service = counts
	s.until(r, looksOnceMore)
	s.put(rolelease.SideService, builder, "late")
	s.ends(r, rolemove.EndDone, "cannot delete", `"m2"`, `"late"`)
	if got := s.waiting(rolelease.SideListener); !slices.Equal(got, []string{"m2", "m3", "late"}) || !r.last.Alarm || !s.group().StartedAt.IsZero() {
		s.fail("at the listener wait %v, alarm %v, and the record says %+v", got, r.last.Alarm, s.group())
	}
	for subject, n := range counts.asked {
		if n != 1 {
			s.fail("the mover asked %d times for the deletion of %s", n, subject)
		}
	}
	if left := s.w.Service.Mail(); len(left) != 2 || len(counts.asked) != 3 {
		s.fail("the mover asked for %v, and at the service lie %v", counts.asked, left)
	}
	s.ends(s.start(rolelease.SideListener), rolemove.EndDone)
	s.quietly(s.start(rolelease.SideService))
	s.has(rolelease.SideService, "late", "m2", "m3")
}

// TestARefusedDeletionCanTakeTheCopyAllTheSame has a leader that has lost the files of both copies. The listener has the
// messages by then.
func TestARefusedDeletionCanTakeTheCopyAllTheSame(t *testing.T) {
	t.Parallel()
	s := served(t, rolelease.SideService, 2)
	s.w.Service.Loses = func(rolemove.Message) bool { return true }
	r := s.start(rolelease.SideListener)
	counts := countsDeletes{Side: r.Service, asked: map[string]int{}}
	r.Service = counts
	s.ends(r, rolemove.EndDone, "cannot delete", `"m2"`, `"m3"`)
	s.has(rolelease.SideListener, "m2", "m3")
	for subject, n := range counts.asked {
		if n != 1 || len(counts.asked) != 2 {
			s.fail("of %d copies, the mover asked %d times for the deletion of %s", len(counts.asked), n, subject)
		}
	}
}

// TestAVoidCopyThatCannotBeDeletedEndsTheStop has a message that is read at the listener once its copy stands. In the next
// try both copies are old ones. If that of the message that was read stands then, the mover asks once more for its
// deletion, and the holder gets it a second time.
func TestAVoidCopyThatCannotBeDeletedEndsTheStop(t *testing.T) {
	t.Parallel()
	for _, isLost := range []bool{false, true} {
		s := served(t, rolelease.SideListener, 2)
		r := s.start(rolelease.SideService)
		counts := countsDeletes{Side: r.Service, asked: map[string]int{}}
		r.Service = counts
		s.until(r, writes(rolemove.ActionHolder))
		s.readsOne(rolelease.SideListener, false)
		words, waits, asks := []string{"cannot delete", `"m2"`}, []string{"m2", "m3"}, []int{1, 2}
		if isLost {
			s.w.Service.Loses = isID("m2")
			words, waits, asks = nil, []string{"m3"}, []int{1, 1}
		} else {
			s.w.Service.Keeps = isID("m2")
		}
		s.ends(r, rolemove.EndDone, words...)
		if s.stopped != 2 {
			s.fail("the group was stopped %d times", s.stopped)
		}
		s.has(rolelease.SideService, waits...)
		if got := slices.Sorted(maps.Values(counts.asked)); !slices.Equal(got, asks) {
			s.fail("the mover asked for deletions: %v", counts.asked)
		}
	}
}

// TestTheCleanUpNamesABrokenMessage has one that the leader lacked in the stop. At the listener the mover marks the lanes
// behind it, and no later reading counts it any more.
func TestTheCleanUpNamesABrokenMessage(t *testing.T) {
	t.Parallel()
	for _, from := range sides {
		s, r := lacksInTheStop(t, from)
		s.w.Side(from).Break(isID("hidden"), true)
		said := ""
		for ended := false; !ended; {
			if ended = s.step(r); r.last.Alarm {
				said += r.last.Cause
			}
		}
		words := map[rolelease.Side]string{rolelease.SideListener: "gives 1", rolelease.SideService: "hidden"}[from]
		if r.last.End != rolemove.EndDone || !strings.Contains(said, words) {
			s.fail("from the %s: %q, and the alarms say %q", from, r.last.End, said)
		}
		s.has(other(from), "m2")
		if left := s.w.Service.Mail(); from == rolelease.SideService && (len(left) != 1 || left[0].ID != "hidden") {
			s.fail("at the service lie %v", left)
		}
	}
}

// TestTheCleanUpLeavesAnEndedMessageToTheService has an end that the service notes after the mover has read its side. Of a
// message that went over before, no sender hears that it ended.
func TestTheCleanUpLeavesAnEndedMessageToTheService(t *testing.T) {
	t.Parallel()
	for id, want := range map[string]struct {
		waits, left []string
		hears       int
	}{
		"hidden": {[]string{"m2"}, []string{"hidden"}, 1},
		"m2":     {[]string{"hidden", "m2"}, nil, 0},
	} {
		s, r := lacksInTheStop(t, rolelease.SideService)
		s.w.Service.Change(isID(id), func(e *rolemove.Message, _ uint64) { e.Outcome = outcome(*e, rolelease.EndExpired, s.now) })
		if s.alarms(r) != (id == "m2") || r.last.End != rolemove.EndDone {
			s.fail("%s has ended: %q, %s", id, r.last.End, r.last.Cause)
		}
		s.has(rolelease.SideListener, want.waits...)
		var left []string
		for _, e := range s.w.Service.Mail() {
			left = append(left, e.ID)
		}
		s.finishEnds(rolelease.SideService)
		if told := s.w.Listener.Told(); !slices.Equal(left, want.left) || len(told) != want.hears {
			s.fail("%s has ended: at the service lie %v, and the senders hear %v", id, left, told)
		}
	}
}

// TestNobodyGetsAMessageOfWhichOneCopyHasEnded has m2 on the side that the group leaves, and in some cases on the other one
// too. It ends where the group is, or is read there, before the move or once the copies stand. That side has told the
// sender and taken its copy away, or it has only noted the end.
func TestNobodyGetsAMessageOfWhichOneCopyHasEnded(t *testing.T) {
	t.Parallel()
	const sent, copied = "sent again by its sender", "copied by an earlier try"
	for _, from := range sides {
		for _, twin := range []string{"there alone", sent, copied} {
			for _, end := range []struct {
				reason string
				isTold bool
				hears  int
				want   []string
			}{
				{"", false, 0, []string{"m2", "m3"}},
				{rolelease.EndExpired, false, 1, []string{"m3"}},
				{rolelease.EndExpired, true, 1, []string{"m3"}},
				{rolelease.EndRefused, false, 1, []string{"m3"}},
				{rolelease.EndRefused, true, 1, []string{"m3"}},
				{rolelease.EndConfirmed, false, 0, []string{"m3"}},
				{rolelease.EndConfirmed, true, 0, []string{"m3"}},
			} {
				for _, isLater := range []bool{false, true} {
					if isLater && twin == copied {
						continue
					}
					t.Run(fmt.Sprintf("from the %s, %s, end %q, told %v, later %v", from, twin, end.reason, end.isTold, isLater), func(t *testing.T) {
						t.Parallel()
						s := served(t, from, 2)
						switch twin {
						case sent:
							s.put(other(from), builder, "m2")
						case copied:
							s.until(s.start(other(from)), writes(rolemove.ActionHolder))
						}
						r := s.start(other(from))
						if isLater {
							s.until(r, writes(rolemove.ActionHolder))
						}
						if end.reason != "" {
							s.letterOf("m2").read = end.reason == rolelease.EndConfirmed
							s.endsAt(from, "m2", end.reason, end.isTold)
						}
						s.ends(r, rolemove.EndDone)
						s.goesOnWith(other(from), end.hears, end.want...)
					})
				}
			}
		}
	}
}

// TestNobodyGetsAMessageThatHasEndedWhereTheGroupGoes has m2 on both sides, and the side that the group goes to has noted
// an end of its own copy.
func TestNobodyGetsAMessageThatHasEndedWhereTheGroupGoes(t *testing.T) {
	t.Parallel()
	for _, from := range sides {
		for _, reason := range []string{rolelease.EndExpired, rolelease.EndRefused} {
			s := served(t, from, 2)
			s.put(other(from), builder, "m2")
			s.endsAt(other(from), "m2", reason, false)
			s.ends(s.start(other(from)), rolemove.EndDone)
			s.goesOnWith(other(from), 1, "m3")
		}
	}
}

// goesOnWith wants these messages on a side, each once, once the role service has told of every end that it has noted.
func (s *stage) goesOnWith(side rolelease.Side, hears int, want ...string) {
	s.t.Helper()
	s.finishEnds(rolelease.SideService)
	s.has(side, want...)
	if got, told := s.waiting(side), s.w.Listener.Told(); len(got) != len(want) || len(told) != hears {
		s.fail("at the %s wait %v, and the senders hear %v", side, got, told)
	}
}

// endsAt has a side note that a message has ended or was read. If it has also told the sender, its copy is gone.
func (s *stage) endsAt(side rolelease.Side, id, reason string, isTold bool) {
	switch {
	case side == rolelease.SideService:
		s.w.Service.Change(isID(id), func(e *rolemove.Message, _ uint64) { e.Outcome = outcome(*e, reason, s.now) })
	case reason == rolelease.EndConfirmed:
		s.w.Listener.Take(isID(id))
	default:
		s.w.Listener.Change(isID(id), func(e *rolemove.Message, sequence uint64) {
			e.End = &rolemove.End{Reason: reason, Store: s.w.Listener.MailStore(builder), Sequence: sequence}
		})
	}
	if isTold {
		s.tellEnd(side, isID(id))
	}
}

// TestAMessageThatEndedAfterItsMoveComesNotBack has the message in the log from before its move, and its copy at the
// service has ended there and is gone.
func TestAMessageThatEndedAfterItsMoveComesNotBack(t *testing.T) {
	t.Parallel()
	for _, reason := range []string{rolelease.EndExpired, rolelease.EndRefused} {
		for _, showsDone := range []bool{false, true} {
			s := served(t, rolelease.SideListener, 2)
			s.w.Listener.ShowsDone = showsDone
			s.ends(s.start(rolelease.SideService), rolemove.EndDone)
			s.endsAt(rolelease.SideService, "m2", reason, true)
			s.quietly(s.start(rolelease.SideListener))
			s.has(rolelease.SideListener, "m3")
			if told := s.w.Listener.Told(); len(told) != 1 {
				s.fail("%s: the senders hear %v", reason, told)
			}
		}
	}
}

// TestNobodyHearsOfAnEndAfterTheMessageWasRead has m2 on both sides, with the mark of an end at the listener. The holder
// has read the other copy at the service.
func TestNobodyHearsOfAnEndAfterTheMessageWasRead(t *testing.T) {
	t.Parallel()
	s := served(t, rolelease.SideService, 2)
	s.put(rolelease.SideListener, builder, "m2")
	s.mark("m2")
	s.endsAt(rolelease.SideService, "m2", rolelease.EndConfirmed, true)
	s.quietly(s.start(rolelease.SideListener))
	s.has(rolelease.SideListener, "m3")
	if told := s.w.Listener.Told(); len(told) != 0 {
		s.fail("the senders hear %v", told)
	}
}

// TestNoCopyGoesOutOfAnEndedMessage has m2 in the log too, from its sender, and so many unread messages that copies go out
// before the stop. The service has told of the end of m2 and taken its copy away, so the mover learns of it only if it
// asks first.
func TestNoCopyGoesOutOfAnEndedMessage(t *testing.T) {
	t.Parallel()
	s := served(t, rolelease.SideService, manyUnread)
	s.put(rolelease.SideListener, builder, "m2")
	s.endsAt(rolelease.SideService, "m2", rolelease.EndExpired, true)
	s.w.Fate = func(a rolemove.Action) rolemovetest.Fate {
		if a.Kind == rolemove.ActionCopy && a.Copy.Message.ID == "m2" {
			s.fail("a copy of m2 goes out")
		}
		return rolemovetest.Arrives
	}
	s.ends(s.start(rolelease.SideListener), rolemove.EndDone)
}

// TestNobodyGetsAnEndedMessageThatOnlyTheStopShows has m2 on the side that the group goes to as well, and the leader there
// lacks it until the stop.
func TestNobodyGetsAnEndedMessageThatOnlyTheStopShows(t *testing.T) {
	t.Parallel()
	for _, from := range sides {
		s := served(t, from, 2)
		s.put(other(from), builder, "m2")
		s.endsAt(from, "m2", rolelease.EndExpired, true)
		s.w.Side(other(from)).Lacks = isID("m2")
		r := s.start(other(from))
		s.stops(r)
		s.w.Side(other(from)).Lacks = nil
		s.ends(r, rolemove.EndDone)
		s.goesOnWith(other(from), 1, "m3")
	}
}

// TestOneNoticeTellsOfTwoEndedCopies has m2 twice in the log: its sender sent it again once the log had forgotten the id.
func TestOneNoticeTellsOfTwoEndedCopies(t *testing.T) {
	t.Parallel()
	s := served(t, rolelease.SideListener, 2)
	s.now = s.now.Add(10 * time.Minute)
	s.put(rolelease.SideListener, builder, "m2")
	if got := s.waiting(rolelease.SideListener); !slices.Equal(got, []string{"m2", "m3", "m2"}) {
		s.fail("in the log wait %v", got)
	}
	s.mark("m2")
	notices := 0
	s.w.Fate = func(a rolemove.Action) rolemovetest.Fate {
		if a.Kind == rolemove.ActionNotice {
			notices++
		}
		return rolemovetest.Arrives
	}
	s.ends(s.start(rolelease.SideService), rolemove.EndDone)
	if notices != 1 {
		s.fail("the mover sends %d notices of one end", notices)
	}
}

// TestTheOtherCopyOfAnEndedMessageGoesNowhere has two copies of m2 at the service: one of a mover, and one of the sender,
// who got no answer at the listener and sent it again. One of them has ended, or both have. A second mover may have to
// finish the move, before or between the deletions, and it does not know what the first one told.
func TestTheOtherCopyOfAnEndedMessageGoesNowhere(t *testing.T) {
	t.Parallel()
	for _, ended := range [][]bool{{true}, {false}, {true, false}} {
		for after := -1; after < 3; after++ {
			s := served(t, rolelease.SideListener, 2)
			s.ends(s.start(rolelease.SideService), rolemove.EndDone)
			s.put(rolelease.SideService, builder, "m2")
			s.w.Service.Change(func(e rolemove.Message) bool { return e.ID == "m2" && slices.Contains(ended, e.Record.Move > 0) }, func(e *rolemove.Message, _ uint64) {
				e.Outcome = outcome(*e, rolelease.EndExpired, s.now)
			})
			r := s.start(rolelease.SideListener)
			if after >= 0 {
				s.until(r, atStep(rolemove.StepClean))
				for range after {
					s.until(r, writes(rolemove.ActionDelete))
					s.act(r)
				}
				r = s.start(rolelease.SideListener)
			}
			s.quietly(r)
			told := len(s.w.Listener.Told())
			s.finishEnds(rolelease.SideService)
			s.has(rolelease.SideListener, "m3")
			if left := s.w.Service.Mail(); told != 1 || len(left) != 0 {
				s.fail("ended %v, a second mover after %d deletions: the movers told %d times, and at the service lie %v", ended, after, told, left)
			}
		}
	}
}

// TestWhatTheServiceKeptIsNotGivenOutAfterItsEnd has a message that the service could not delete after its move. It ends at
// the listener, and then the group goes to the service again.
func TestWhatTheServiceKeptIsNotGivenOutAfterItsEnd(t *testing.T) {
	t.Parallel()
	s := served(t, rolelease.SideService, 2)
	s.w.Service.Keeps = isID("m2")
	s.ends(s.start(rolelease.SideListener), rolemove.EndDone, "cannot delete")
	s.w.Service.Keeps = nil
	s.mark("m2")
	s.ends(s.start(rolelease.SideService), rolemove.EndDone)
	s.has(rolelease.SideService, "m3")
	if told := s.w.Listener.Told(); len(told) != 1 {
		s.fail("the senders hear %v", told)
	}
}

// TestARepeatOfTheSenderCountsAsThere has a sender that heard nothing and sent its message again, now to the new side.
func TestARepeatOfTheSenderCountsAsThere(t *testing.T) {
	t.Parallel()
	for _, from := range sides {
		for _, isRead := range []bool{false, true} {
			s, r := lacksInTheStop(t, from)
			s.put(other(from), builder, "hidden")
			want := []string{"hidden", "m2"}
			if isRead {
				s.w.Side(other(from)).Take(isID("hidden"))
				want = want[1:]
			}
			s.quietly(r)
			s.has(other(from), want...)
			if got := s.waiting(other(from)); len(got) != len(want) {
				s.fail("the repeat was read: %v, and at the %s wait %v", isRead, other(from), got)
			}
		}
	}
}

// foundByTheCleanUp is a move that has found a message in a step of the clean-up and is about to ask the other side about it.
func foundByTheCleanUp(t *testing.T, from rolelease.Side, step rolemove.Step) (*stage, *runner, string) {
	t.Helper()
	var s *stage
	var r *runner
	id := "hidden"
	if step == rolemove.StepClean {
		s, r = lacksInTheStop(t, from)
	} else {
		id = "late"
		s = served(t, from, 1)
		r = s.start(other(from))
		s.until(r, looksOnceMore)
		s.put(from, builder, id)
	}
	d := s.until(r, func(d rolemove.Decision) bool {
		return d.State.Step == step && len(d.Actions) == 0 && len(d.State.Asked) > 0 &&
			(step != rolemove.StepLook || d.State.LateAt.Sequence > 0)
	})
	if d.End != "" {
		t.Fatalf("the mover ended before asking about %s: %+v", id, d)
	}
	return s, r, id
}

func TestTheCleanUpRemembersWhatTheNextReadingLacks(t *testing.T) {
	t.Parallel()
	for _, from := range sides {
		for _, step := range []rolemove.Step{rolemove.StepClean, rolemove.StepLook} {
			t.Run(fmt.Sprintf("from %s in step %d", from, step), func(t *testing.T) {
				t.Parallel()
				s, r, id := foundByTheCleanUp(t, from, step)
				s.w.Side(from).Lacks = isID(id)
				s.put(from, builder, "newer")
				if !s.alarms(r) || r.last.End != rolemove.EndDone {
					s.fail("the mover ended with %q, alarm %v: %s", r.last.End, r.last.Alarm, r.last.Cause)
				}
				if got := s.waiting(other(from)); !slices.Equal(got, []string{"m2", id, "newer"}) {
					s.fail("at the %s wait %v", other(from), got)
				}
				s.stays(other(from))
			})
		}
	}
}

// TestAMessageThatIsReadBetweenTwoReadingsOfTheCleanUpGoesNowhere has a holder that got the message before the stop and
// confirms it only now. The service notes that under the id of the copy, which can be one of an earlier move.
func TestAMessageThatIsReadBetweenTwoReadingsOfTheCleanUpGoesNowhere(t *testing.T) {
	t.Parallel()
	for _, from := range sides {
		for _, step := range []rolemove.Step{rolemove.StepClean, rolemove.StepLook} {
			s, r, id := foundByTheCleanUp(t, from, step)
			s.endsAt(from, id, rolelease.EndConfirmed, true)
			s.quietly(r)
			s.has(other(from), "m2")
		}
	}
	s := served(t, rolelease.SideListener, 2)
	s.ends(s.start(rolelease.SideService), rolemove.EndDone)
	s.w.Service.Lacks = isID("m2")
	r := s.start(rolelease.SideListener)
	s.until(r, atStep(rolemove.StepClean))
	s.w.Service.Lacks = nil
	s.until(r, func(d rolemove.Decision) bool { return len(d.Actions) == 0 && len(d.State.Asked) > 0 })
	s.endsAt(rolelease.SideService, "m2", rolelease.EndConfirmed, true)
	s.quietly(r)
	s.has(rolelease.SideListener, "m3")
}

// TestAMoverThatDiesInTheSecondLookHidesNothing has a mover end once it has found a message in step 10 and written nothing.
// The next one finds it, or says that the leader counts one that it does not give.
func TestAMoverThatDiesInTheSecondLookHidesNothing(t *testing.T) {
	t.Parallel()
	for _, from := range sides {
		s, _, id := foundByTheCleanUp(t, from, rolemove.StepLook)
		next := s.start(other(from))
		if !s.alarms(next) || next.last.End != rolemove.EndDone {
			s.fail("the next mover ended with %q: %s", next.last.End, next.last.Cause)
		}
		s.has(other(from), id, "m2")

		s, _, id = foundByTheCleanUp(t, from, rolemove.StepLook)
		s.w.Side(from).Break(isID(id), true)
		s.put(from, builder, "later")
		names := map[rolelease.Side][]string{rolelease.SideListener: {"lists", "gives"}, rolelease.SideService: {id, sender}}[from]
		s.ends(s.start(other(from)), rolemove.EndDone, names...)
		s.has(other(from), "later", "m2")
		if !slices.Contains(s.waiting(from), id) {
			s.fail("the place covers %s, which no mover has carried over", id)
		}
	}
}

func TestTheSecondLookNamesWhatItCannotReadBeforeALaterMessage(t *testing.T) {
	t.Parallel()
	s := served(t, rolelease.SideListener, 1)
	r := s.start(rolelease.SideService)
	s.until(r, looksOnceMore)
	s.put(rolelease.SideListener, builder, "broken")
	s.w.Listener.Break(isID("broken"), true)
	s.put(rolelease.SideListener, builder, "late")
	s.ends(r, rolemove.EndDone, "lists", "gives")
	if !r.last.Alarm || strings.Contains(r.last.Cause, "wait unread") {
		s.fail("the end says %q", r.last.Cause)
	}
	s.has(rolelease.SideService, "late", "m2")
	if !slices.Contains(s.waiting(rolelease.SideListener), "broken") {
		s.fail("the place covers the message that the leader did not give")
	}
}

func TestAnUnansweredCopyIsVoidEvenWhenNoReadingShowsIt(t *testing.T) {
	t.Parallel()
	s := served(t, rolelease.SideService, manyUnread)
	r := s.start(rolelease.SideListener)
	s.until(r, writes(rolemove.ActionCopy))
	copied := first(r.last).Copy.Message
	if copied.ID != "m2" {
		t.Fatalf("the first copy is %s", copied.ID)
	}
	s.fate(rolemovetest.Late)
	s.act(r)
	if d := s.until(r, writes(rolemove.ActionCopy)); first(d).Copy.Message.StoredID != copied.StoredID {
		t.Fatalf("the next copy is %s", first(d).Copy.Message.ID)
	}
	s.fate(rolemovetest.Refused)
	s.act(r)
	s.w.Fate = nil
	s.letterOf("m2").read = true
	s.endsAt(rolelease.SideService, "m2", rolelease.EndConfirmed, true)
	s.ends(r, rolemove.EndDone)
	if result := s.w.Land(0); result.State != rolemove.WriteDone {
		s.fail("the late write: %+v", result)
	}
	if !slices.Contains(s.group().Place.Void, copied.StoredID) {
		s.fail("the place does not name the unanswered copy %s", copied.StoredID)
	}
	if got := s.waiting(rolelease.SideListener); slices.Contains(got, "m2") || len(got) != manyUnread-1 {
		s.fail("at the listener wait %v", got)
	}
}

func TestALateDeletionTakesNoCopyOfTheCleanUp(t *testing.T) {
	t.Parallel()
	s := served(t, rolelease.SideListener, manyUnread)
	s.put(rolelease.SideListener, builder, "hidden")
	r := s.start(rolelease.SideService)
	s.until(r, record(roles.GroupMoving))
	s.w.Listener.Lacks = isID("hidden")
	s.until(r, writes(rolemove.ActionDelete))
	s.fate(rolemovetest.Late)
	s.act(r)
	s.w.Fate = nil
	s.until(r, atStep(rolemove.StepClean))
	s.w.Listener.Lacks = nil
	s.ends(r, rolemove.EndDone)
	if result := s.w.Land(0); result.State != rolemove.WriteDone {
		s.fail("the late deletion: %+v", result)
	}
	if got := s.waiting(rolelease.SideService); !slices.Contains(got, "hidden") || len(got) != manyUnread+1 {
		s.fail("at the service wait %v", got)
	}
}

// TestARefusedLateCopyDoesNotKeepTheMoveOpen has a message that is too large for the other side. It stays where it lies, and
// the next move back brings the group to it, unless the place of step 8 covers it already.
func TestARefusedLateCopyDoesNotKeepTheMoveOpen(t *testing.T) {
	t.Parallel()
	for _, from := range sides {
		for _, step := range []rolemove.Step{rolemove.StepClean, rolemove.StepLook} {
			t.Run(fmt.Sprintf("from %s in step %d", from, step), func(t *testing.T) {
				t.Parallel()
				var s *stage
				var r *runner
				if step == rolemove.StepClean {
					s, r = lacksInTheStop(t, from)
				} else {
					s = served(t, from, 1)
					r = s.start(other(from))
					s.until(r, looksOnceMore)
					s.put(from, builder, "hidden")
				}
				s.w.Side(other(from)).Limit = 4
				s.ends(r, rolemove.EndDone, builder.Key(), "hidden", sender, "message size")
				if !r.last.Alarm {
					s.fail("the final decision names no refused copy")
				}
				s.stays(other(from))
				s.has(other(from), "m2")
				if h, _ := s.w.Side(from).Holder(builder); h.Lease.Holder != nil {
					s.fail("the leaving side still names a holder")
				}
				if from == rolelease.SideListener && step == rolemove.StepClean {
					return
				}
				s.w.Side(other(from)).Limit = 0
				s.ends(s.start(from), rolemove.EndDone)
				s.has(from, "hidden", "m2")
			})
		}
	}
}

func TestTheSecondLookTriesARefusedCopyOnceMore(t *testing.T) {
	t.Parallel()
	for _, from := range sides {
		s, r := lacksInTheStop(t, from)
		s.w.Side(other(from)).Limit = 4
		if d := s.until(r, looksOnceMore); !d.Alarm || !strings.Contains(d.Cause, "hidden") {
			s.fail("step 9 ends with the alarm %v: %q", d.Alarm, d.Cause)
		}
		s.w.Side(other(from)).Limit = 0
		if !s.alarms(r) || r.last.End != rolemove.EndDone || r.last.Cause != "" {
			s.fail("the mover ended with %q: %s", r.last.End, r.last.Cause)
		}
		s.has(other(from), "hidden", "m2")
	}
}

// TestARefusedHolderKeepsNoLateMessageBack has a store refuse the holder of step 9 before the leader shows the message that
// it lacked in the stop.
func TestARefusedHolderKeepsNoLateMessageBack(t *testing.T) {
	t.Parallel()
	s, r := lacksInTheStop(t, rolelease.SideService)
	s.w.Service.Lacks = isID("hidden")
	s.until(r, writes(rolemove.ActionHolder))
	s.fate(rolemovetest.Refused)
	s.act(r)
	s.w.Fate, s.w.Service.Lacks = nil, nil
	s.ends(r, rolemove.EndBlocked)
	if got := s.waiting(rolelease.SideListener); !slices.Equal(got, []string{"m2", "hidden"}) {
		s.fail("at the listener wait %v", got)
	}
}

func TestALateCopyGoesOutAgainAfterItsCutoffWasLost(t *testing.T) {
	t.Parallel()
	for _, from := range sides {
		s, r, id := foundByTheCleanUp(t, from, rolemove.StepLook)
		s.until(r, writes(rolemove.ActionCopy))
		there := s.w.Side(other(from))
		there.LoseCutoff(there.MailStore(builder))
		if !s.alarms(r) || r.last.End != rolemove.EndDone || r.last.Cause != "" {
			s.fail("the mover ended with %q: %s", r.last.End, r.last.Cause)
		}
		s.has(other(from), id, "m2")
	}
}

// TestALateCopyThatWasReadComesNotAgain has a mover end after it has sent a late copy. The holder reads that one before the
// next mover starts.
func TestALateCopyThatWasReadComesNotAgain(t *testing.T) {
	t.Parallel()
	for _, from := range sides {
		s, r, id := foundByTheCleanUp(t, from, rolemove.StepLook)
		s.until(r, writes(rolemove.ActionCopy))
		s.act(r)
		s.endsAt(other(from), id, rolelease.EndConfirmed, true)
		s.quietly(s.start(other(from)))
		s.has(other(from), "m2")
	}
}

// TestAMessageThatLiesTwiceComesLateOnce has a sender that sent its message again once the log had forgotten the id. The
// leader lacks both in the stop.
func TestAMessageThatLiesTwiceComesLateOnce(t *testing.T) {
	t.Parallel()
	s := served(t, rolelease.SideListener, 1)
	s.put(rolelease.SideListener, builder, "hidden")
	s.now = s.now.Add(10 * time.Minute)
	s.put(rolelease.SideListener, builder, "hidden")
	s.w.Listener.Lacks = isID("hidden")
	r := s.start(rolelease.SideService)
	s.until(r, atStep(rolemove.StepClean))
	s.w.Listener.Lacks = nil
	if !s.alarms(r) || r.last.End != rolemove.EndDone || r.last.Cause != "" {
		s.fail("the mover ended with %q: %s", r.last.End, r.last.Cause)
	}
	if got := s.waiting(rolelease.SideService); !slices.Equal(got, []string{"m2", "hidden"}) {
		s.fail("at the service wait %v", got)
	}
}
