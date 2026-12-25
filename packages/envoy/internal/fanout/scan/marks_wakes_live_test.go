//go:build natslive

// The marked wakes on the owner lane: each WriteMarkWake the core decides is stored on its owner's
// lane as a marked_mail message under the id its kind chooses, a copy's first wake once the copy is
// stored, and project wakes never reach that lane.

package scan_test

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// ownerLane is the rig's owner's lane.
const ownerLane = native.OwnerWakePrefix + nativeaccounts.RigOwner

// storedWake is a marked_mail message on the owner's lane: its Nats-Msg-Id, its sequence and stored
// time in ENVOY_NOTIFICATIONS, and what it holds.
type storedWake struct {
	id   string
	seq  uint64
	at   time.Time
	mail native.MarkedMail
}

// storedWakes are the marked_mail messages on the owner's lane, oldest first.
func (w *marksWorld) storedWakes(t *testing.T) []storedWake {
	t.Helper()
	var out []storedWake
	for _, msg := range w.messagesOn(t, bus.Stream, ownerLane) {
		m, err := native.DecodeLaneMessage(msg.Data)
		if err != nil {
			t.Fatalf("a message on the owner's lane at %d does not decode: %v", msg.Sequence, err)
		}
		if m.MarkedMail != nil {
			out = append(out, storedWake{id: natsgo.Header(msg.Header).Get(jetstream.MsgIDHeader), seq: msg.Sequence, at: msg.Time, mail: *m.MarkedMail})
		}
	}
	return out
}

// wakesOf are the stored wakes naming sid, oldest first.
func (w *marksWorld) wakesOf(t *testing.T, sid string) []storedWake {
	t.Helper()
	var out []storedWake
	for _, s := range w.storedWakes(t) {
		if s.mail.Session == sid {
			out = append(out, s)
		}
	}
	return out
}

// copyWakeID is the id of sid's copy wake whose oldest waiting copy is the source at oldest, for a
// record that standingOf planted, whose P is 1.
func (w *marksWorld) copyWakeID(sid string, oldest uint64) string {
	return marks.WakeID(w.wake, sid, ownerLane, 1, oldest)
}

// rewakeID is the id of sid's re-wake in interval, for a record that standingOf planted, whose P
// is 1.
func (w *marksWorld) rewakeID(sid string, interval int64) string {
	return marks.RewakeID(w.wake, sid, ownerLane, 1, interval)
}

// awaitWakeID waits up to ten seconds for a stored wake under id, moving fake by step at each read
// where fake is not nil, and returns it.
func (w *marksWorld) awaitWakeID(t *testing.T, fake *clocktest.Fake, step time.Duration, what, id string) storedWake {
	t.Helper()
	wakes := awaitWithin(t, 10*time.Second, fake, step, what, func() ([]storedWake, bool) {
		wakes := w.storedWakes(t)
		return wakes, slices.ContainsFunc(wakes, func(s storedWake) bool { return s.id == id })
	})
	return wakes[slices.IndexFunc(wakes, func(s storedWake) bool { return s.id == id })]
}

// awaitWithin waits up to d for read to hold, moving fake by step before each read where fake is not
// nil, and fails the test where it does not, so a control that stores no wake fails at once.
func awaitWithin[T any](t *testing.T, d time.Duration, fake *clocktest.Fake, step time.Duration, what string, read func() (T, bool)) T {
	t.Helper()
	var last T
	for deadline := time.Now().Add(d); ; time.Sleep(50 * time.Millisecond) {
		if fake != nil {
			fake.Advance(step)
		}
		var ok bool
		if last, ok = read(); ok {
			return last
		}
		if time.Now().After(deadline) {
			t.Fatalf("gave up after %s waiting for %s; last read: %+v", d, what, last)
		}
	}
}

// awaitPresenceTaken waits until the owner's checkpoint names envoy_presence at or past put, so the
// core holds that presence, moving fake as it waits.
func (w *marksWorld) awaitPresenceTaken(t *testing.T, fake *clocktest.Fake, put uint64) {
	t.Helper()
	awaitWithin(t, 10*time.Second, fake, 50*time.Millisecond, "the owner's checkpoint to pass the presence put", func() (uint64, bool) {
		c := w.fullCheckpoint(t, 0)
		if c.PresenceSeq == nil {
			return 0, false
		}
		return *c.PresenceSeq, *c.PresenceSeq >= put
	})
}

// awaitFirstWeighing waits until the owner's core has weighed its sessions' presence once past the
// presence tail, which a filler session's put taken shows: a new core counts each marked session's
// presence as having stood until then, so a copy waiting at that first weighing owes a lapse wake.
func (w *marksWorld) awaitFirstWeighing(t *testing.T, fake *clocktest.Fake) {
	t.Helper()
	w.awaitPresenceTaken(t, fake, fanouttest.PutPresence(t, w.ops, w.sessionIn(t, "ses_filler", 0), "instance-filler"))
}

// awaitFirstCopy waits up to ten seconds for the first copy in c's mailbox, moving fake as it waits.
func (w *marksWorld) awaitFirstCopy(t *testing.T, fake *clocktest.Fake, c *fanouttest.HeadContext) bus.SubjectMessage {
	t.Helper()
	return awaitWithin(t, 10*time.Second, fake, 50*time.Millisecond, "a copy in "+c.SID+"'s mailbox", func() (bus.SubjectMessage, bool) {
		got := w.mailboxCopies(t, c)
		if len(got) == 0 {
			return bus.SubjectMessage{}, false
		}
		return got[0], true
	})
}

// projectWakeLog takes each project wake the partition hands on (MarksHooks.ProjectWakeDecided).
type projectWakeLog struct {
	mu  sync.Mutex
	all []protocol.Write
}

func (l *projectWakeLog) take(w protocol.Write) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.all = append(l.all, w)
}

// of are the project wakes of sid, in order.
func (l *projectWakeLog) of(sid string) []protocol.Write {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []protocol.Write
	for _, w := range l.all {
		if w.Session == sid {
			out = append(out, w)
		}
	}
	return out
}

// markedOwner activates partition 0 of the world's owner on fake, checking absence each 100 ms of
// it, with project wakes taken by projects where it is not nil, and waits for its marks gate.
func (w *marksWorld) markedOwner(t *testing.T, holder string, fake *clocktest.Fake, rewake time.Duration, projects *projectWakeLog) *activated {
	t.Helper()
	loop := marksOn()
	loop.RewakeInterval = rewake
	cfg := w.marksConfig(holder, loop)
	cfg.Clock, cfg.CheckpointEvery = fake, 100*time.Millisecond
	if projects != nil {
		cfg.MarksHooks.ProjectWakeDecided = projects.take
	}
	a := w.activate(t, 0, cfg, 0)
	awaitGate(t, a.Partition)
	return a
}

// Ordinary and backfilled project wakes beside copy and lapse mark wakes: three marked sessions,
// one with no presence, one whose presence put the core holds and one moved with a backfill, and two
// unmarked sessions, one live and one moved, each sent a message. Only the WriteMarkWakes reach the
// owner's lane: each marked session's copy wake under marks.WakeID and, once the present session's
// put lapses on the owner's clock, its lapse wake under marks.LapseWakeID, each naming only the
// session and its oldest waiting time, and nothing else is stored there. Each project WriteWake, the
// live ones and the backfill's, keeps its project destinations, and the present session owes none.
func TestMarkWakesAndProjectWakesUseDifferentLanes(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{PresenceAge: presenceAge})
	marked, lapsing, unmarked := w.sessionIn(t, "ses_lanes_marked", 0), w.sessionIn(t, "ses_lanes_lapsing", 0), w.sessionIn(t, "ses_lanes_unmarked", 0)
	movedMarked, movedUnmarked := w.sessionIn(t, "ses_lanes_moved_marked", 0), w.sessionIn(t, "ses_lanes_moved_unmarked", 0)
	for _, sid := range []string{marked, lapsing, movedMarked} {
		w.plantRecord(t, sid, w.standingOf(1))
	}
	contexts := map[string]*fanouttest.HeadContext{}
	for _, sid := range []string{marked, lapsing, unmarked} {
		contexts[sid] = w.owned(t, sid, ctxN(1), 1)
	}
	fake := clocktest.New(time.Now())
	var projects projectWakeLog
	w.markedOwner(t, "fanout-a", fake, 0, &projects)
	for _, c := range contexts {
		w.awaitRegistered(t, c)
	}
	put := fanouttest.PutPresence(t, w.ops, lapsing, "instance-a")
	putAt := w.messageTime(t, "KV_"+native.PresenceBucket, put)
	w.awaitPresenceTaken(t, fake, put)

	mail := map[string]uint64{}
	for _, sid := range []string{marked, lapsing, unmarked, movedMarked, movedUnmarked} {
		mail[sid] = w.directMail(t, sid)
	}
	for i, sid := range []string{movedMarked, movedUnmarked} {
		m := w.heads.ContextOf(sid, native.NewContextAuthority(native.ProjectScopePerson, false, contextProjects(t, ctxN(1)), nativeaccounts.RigOwner, 1))
		m.RegisterTransfer(listenerwire.CatchupHeadTransfer{ID: fmt.Sprintf("%032x", i+1), Start: mail[sid] - 1}, "notifications.>")
		contexts[sid] = m
	}
	for _, c := range contexts {
		w.awaitFirstCopy(t, fake, c)
	}
	lapse := marks.LapseWakeID(w.wake, lapsing, ownerLane, 1, mail[lapsing], put)
	fake.Set(putAt.Add(presenceAge + 500*time.Millisecond))
	w.awaitWakeID(t, fake, 10*time.Millisecond, "the lapse wake of "+lapsing, lapse)
	for _, sid := range []string{marked, lapsing, movedMarked} {
		w.awaitWakeID(t, nil, 0, "the copy wake of "+sid, w.copyWakeID(sid, mail[sid]))
	}
	time.Sleep(500 * time.Millisecond)

	want := map[string]native.MarkedMail{lapse: {Session: lapsing, OldestWaitingAt: w.storedAt(t, mail[lapsing])}}
	for _, sid := range []string{marked, lapsing, movedMarked} {
		want[w.copyWakeID(sid, mail[sid])] = native.MarkedMail{Session: sid, OldestWaitingAt: w.storedAt(t, mail[sid])}
	}
	got := map[string]native.MarkedMail{}
	for _, m := range w.lane(t) {
		if m.msg.MarkedMail == nil {
			t.Errorf("the owner's lane holds %+v under %s, want marked wakes alone", m.msg, m.id)
			continue
		}
		if _, twice := got[m.id]; twice {
			t.Errorf("the owner's lane holds the wake %s twice", m.id)
		}
		got[m.id] = *m.msg.MarkedMail
	}
	for id, mm := range want {
		if g, ok := got[id]; !ok || g.Session != mm.Session || !g.OldestWaitingAt.Equal(mm.OldestWaitingAt) {
			t.Errorf("the owner's lane holds %+v (stored %t) under %s, want %+v", g, ok, id, mm)
		}
	}
	for id, g := range got {
		if _, ok := want[id]; !ok {
			t.Errorf("the owner's lane holds the wake %+v under %s, which no WriteMarkWake owes", g, id)
		}
	}
	for _, sid := range []string{marked, unmarked, movedMarked, movedUnmarked} {
		wakes := projects.of(sid)
		if len(wakes) == 0 {
			t.Errorf("no project wake of %s reached its project path", sid)
		}
		for _, pw := range wakes {
			if pw.Kind != protocol.WriteWake || !slices.Equal(pw.Projects, []string{project}) || pw.MarkWake != nil {
				t.Errorf("a project wake of %s is %+v, want a WriteWake on %s's lane alone", sid, pw, project)
			}
		}
	}
	if wakes := projects.of(lapsing); len(wakes) != 0 {
		t.Errorf("the present %s owes the project wakes %+v, want none", lapsing, wakes)
	}
}

// The wake is stored on the copy's store: its first wake goes once the copy is stored, a later wake
// of another kind is a new message, and every marked session that mail waits for gets its wake.
func TestTheWakeIsStoredOnTheCopysStore(t *testing.T) {
	t.Run("a presence lapse after a copy wake at the same lowest unhandled copy", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{PresenceAge: presenceAge})
		sid := w.sessionIn(t, "ses_cr50", 0)
		w.plantRecord(t, sid, w.standingOf(1))
		c := w.owned(t, sid, ctxN(1), 1)
		fake := clocktest.New(time.Now())
		w.markedOwner(t, "fanout-a", fake, 0, nil)
		w.awaitRegistered(t, c)
		put := fanouttest.PutPresence(t, w.ops, sid, "instance-a")
		putAt := w.messageTime(t, "KV_"+native.PresenceBucket, put)
		w.awaitPresenceTaken(t, fake, put)

		mail := w.directMail(t, sid)
		copied := w.awaitFirstCopy(t, fake, c)
		first := w.awaitWakeID(t, fake, 10*time.Millisecond, "the copy wake of "+sid, w.copyWakeID(sid, mail))
		if first.at.Before(copied.Time) {
			t.Errorf("the copy wake is stored at %s, before its copy at %s", first.at, copied.Time)
		}
		fake.Set(putAt.Add(presenceAge + 500*time.Millisecond))
		lapse := w.awaitWakeID(t, fake, 10*time.Millisecond, "the lapse wake of "+sid, marks.LapseWakeID(w.wake, sid, ownerLane, 1, mail, put))
		time.Sleep(500 * time.Millisecond)
		wakes := w.wakesOf(t, sid)
		if len(wakes) != 2 || wakes[0].id != first.id || wakes[1].id != lapse.id || first.seq == lapse.seq {
			t.Fatalf("the owner's lane holds the wakes %+v of %s, want the copy wake, then the lapse wake as a new message", wakes, sid)
		}
		for _, s := range wakes {
			if s.mail.Session != sid || !s.mail.OldestWaitingAt.Equal(w.storedAt(t, mail)) {
				t.Errorf("the wake %s names %+v, want %s and the copy's source's stored time", s.id, s.mail, sid)
			}
		}
	})
	t.Run("a copy wake while wake-key does not read waits for the key", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{})
		sid := w.sessionIn(t, "ses_cr49", 0)
		w.plantRecord(t, sid, w.standingOf(1))
		c := w.owned(t, sid, ctxN(1), 1)
		fake := clocktest.New(time.Now())
		w.markedOwner(t, "fanout-a", fake, 0, nil)
		w.awaitRegistered(t, c)
		w.awaitFirstWeighing(t, fake)
		fanouttest.HeldPurge(t, w.ops, "$KV."+native.FanoutBucket+"."+native.WakeKeyKey)

		mail := w.directMail(t, sid)
		w.awaitFirstCopy(t, fake, c)
		requireNever(t, 3*time.Second, "a wake of "+sid+" stored while wake-key does not read", func() (string, bool) {
			fake.Advance(10 * time.Millisecond)
			wakes := w.wakesOf(t, sid)
			return fmt.Sprintf("the owner's lane holds the wakes %+v", wakes), len(wakes) != 0
		})
		key := w.plantWakeKey(t)
		want := marks.WakeID(key, sid, ownerLane, 1, mail)
		wake := w.awaitWakeID(t, fake, 10*time.Millisecond, "the held copy wake of "+sid+" under the key once it reads", want)
		time.Sleep(500 * time.Millisecond)
		if wakes := w.wakesOf(t, sid); len(wakes) != 1 || wakes[0].id != want {
			t.Fatalf("the owner's lane holds the wakes %+v of %s, want the copy wake alone under the stored key, %s", wakes, sid, want)
		}
		if wake.mail.Session != sid || !wake.mail.OldestWaitingAt.Equal(w.storedAt(t, mail)) {
			t.Errorf("the wake %s names %+v, want %s and the copy's source's stored time", wake.id, wake.mail, sid)
		}
	})
	t.Run("100 marked sessions, 67 of them with session mail", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{})
		sessions := make([]string, 100)
		contexts := make([]*fanouttest.HeadContext, 100)
		for i := range sessions {
			sessions[i] = w.sessionIn(t, fmt.Sprintf("ses_hundred_%03d", i), 0)
			w.plantRecord(t, sessions[i], w.standingOf(1))
			contexts[i] = w.owned(t, sessions[i], ctxN(1), 1)
		}
		cfg := w.marksConfig("fanout-a", marksOn())
		cfg.CheckpointEvery = 100 * time.Millisecond
		w.startMarked(t, cfg)
		for _, c := range contexts[:67] {
			w.awaitRegistered(t, c)
		}
		var lastPut uint64
		for _, sid := range sessions[57:67] {
			lastPut = fanouttest.PutPresence(t, w.ops, sid, "instance-frozen")
		}
		w.awaitPresenceTaken(t, nil, lastPut)
		mail := map[string]uint64{}
		for i, sid := range sessions[:67] {
			if i < 34 {
				mail[sid] = w.directMail(t, sid)
				continue
			}
			mail[sid] = w.publish(t, w.writer, &natsgo.Msg{Subject: contracts.AgentSubject(contracts.NoProject, sid), Data: []byte(`{"test":"no project"}`)})
		}

		byID := awaitWithin(t, 15*time.Second, nil, 0, "a wake of each of the 67 sessions with session mail", func() (map[string]storedWake, bool) {
			byID := map[string]storedWake{}
			for _, s := range w.storedWakes(t) {
				byID[s.id] = s
			}
			for _, sid := range sessions[:67] {
				if _, ok := byID[w.copyWakeID(sid, mail[sid])]; !ok {
					return byID, false
				}
			}
			return byID, true
		})
		time.Sleep(500 * time.Millisecond)
		bySession := map[string][]storedWake{}
		for _, s := range w.storedWakes(t) {
			bySession[s.mail.Session] = append(bySession[s.mail.Session], s)
		}
		for i, sid := range sessions[:67] {
			wake := byID[w.copyWakeID(sid, mail[sid])]
			if at := w.storedAt(t, mail[sid]); !wake.mail.OldestWaitingAt.Equal(at) {
				t.Errorf("%s's wake names its oldest waiting time %s, want its message's stored time %s", sid, wake.mail.OldestWaitingAt, at)
			}
			copies := w.mailboxCopies(t, contexts[i])
			if len(copies) != 1 || wake.at.Before(copies[0].Time) {
				t.Errorf("%s's wake is stored at %s, want it after its copy's store (copies %+v)", sid, wake.at, copies)
			}
			if got := bySession[sid]; len(got) != 1 {
				t.Errorf("the owner's lane holds the wakes %+v of %s, want its copy wake alone", got, sid)
			}
		}
		for _, sid := range sessions[67:] {
			if got := bySession[sid]; len(got) != 0 {
				t.Errorf("the owner's lane holds the wakes %+v of %s, which has no session mail", got, sid)
			}
		}
	})
}

// A marked session whose copy waits is woken again within each re-wake interval, an hour here on the
// owner's clock: its copy wake, then a wake under marks.RewakeID of each interval the owner's clock
// enters an hour or more after the session's last wake, each a new message, and none within an hour
// of the last.
func TestTheWakeIsStoredAgainEachInterval(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_rewake", 0)
	w.plantRecord(t, sid, w.standingOf(1))
	c := w.owned(t, sid, ctxN(1), 1)
	fake := clocktest.New(time.Now())
	w.markedOwner(t, "fanout-a", fake, time.Hour, nil)
	w.awaitRegistered(t, c)
	w.awaitFirstWeighing(t, fake)
	mail := w.directMail(t, sid)
	w.awaitFirstCopy(t, fake, c)
	copyWake := w.awaitWakeID(t, fake, 10*time.Millisecond, "the copy wake of "+sid, w.copyWakeID(sid, mail))

	interval := func(at time.Time) int64 { return at.UnixNano() / int64(time.Hour) }
	base := w.storedAt(t, mail).Add(time.Hour).Truncate(time.Hour).Add(time.Hour)
	ids := []string{copyWake.id}
	for i, at := range []time.Duration{30 * time.Minute, time.Hour + 40*time.Minute, 2*time.Hour + 50*time.Minute} {
		fake.Set(base.Add(at))
		id := w.rewakeID(sid, interval(base.Add(at)))
		w.awaitWakeID(t, fake, 10*time.Millisecond, fmt.Sprintf("the re-wake %d of %s", i+1, sid), id)
		ids = append(ids, id)
		if i == 0 {
			fake.Set(base.Add(time.Hour + 20*time.Minute))
			for range 10 {
				fake.Advance(100 * time.Millisecond)
				time.Sleep(50 * time.Millisecond)
			}
			if got := w.wakesOf(t, sid); len(got) != 2 {
				t.Fatalf("within an hour of its re-wake the owner's lane holds the wakes %+v of %s, want the copy wake and one re-wake", got, sid)
			}
		}
	}
	time.Sleep(500 * time.Millisecond)
	var got []string
	for _, s := range w.wakesOf(t, sid) {
		got = append(got, s.id)
		if s.mail.Session != sid || !s.mail.OldestWaitingAt.Equal(w.storedAt(t, mail)) {
			t.Errorf("the wake %s names %+v, want %s and its waiting copy's source's stored time", s.id, s.mail, sid)
		}
	}
	if !slices.Equal(got, ids) {
		t.Errorf("the owner's lane holds the wakes %q of %s, want the copy wake and one re-wake of each interval, %q", got, sid, ids)
	}
}

// ENVOY_NOTIFICATIONS' duplicate window merges a repeated wake, so a session and its lane hold one
// wake for each interval: a second copy while the first waits owes the same copy wake, which the
// owner publishes again and the stream keeps once; and after a takeover within the same re-wake
// interval, the new owner's re-wake, decided at its first check with no wake of its own yet, takes
// the id of the deposed owner's re-wake of that interval, and the stream keeps that one once. The
// session's presence stands throughout, so neither owner owes it a lapse wake.
func TestRepeatedWakesMergeInTheDuplicateWindow(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{PresenceAge: 6 * time.Hour})
	sid := w.sessionIn(t, "ses_merged", 0)
	w.plantRecord(t, sid, w.standingOf(1))
	c := w.owned(t, sid, ctxN(1), 1)
	fake := clocktest.New(time.Now())
	a := w.markedOwner(t, "fanout-a", fake, time.Hour, nil)
	published := a.proxy.RecordPublishes(ownerLane)
	w.awaitRegistered(t, c)
	w.awaitPresenceTaken(t, fake, fanouttest.PutPresence(t, w.ops, sid, "instance-a"))
	first := w.directMail(t, sid)
	w.awaitFirstCopy(t, fake, c)
	copyID := w.copyWakeID(sid, first)
	w.awaitWakeID(t, fake, 10*time.Millisecond, "the copy wake of "+sid, copyID)
	second := w.directMail(t, sid)
	awaitWithin(t, 10*time.Second, fake, 10*time.Millisecond, "the copy wake of the second message published again", func() ([]string, bool) {
		ids := publishedIDs(t, published)
		return ids, countOf(ids, copyID) == 2
	})
	awaitWithin(t, 10*time.Second, fake, 10*time.Millisecond, "A's checkpoint to pass the second message", func() (uint64, bool) {
		got := w.checkpoint(t, 0)
		return got, got >= second
	})

	interval := func(at time.Time) int64 { return at.UnixNano() / int64(time.Hour) }
	base := w.storedAt(t, second).Add(time.Hour).Truncate(time.Hour).Add(time.Hour)
	rewakeID := w.rewakeID(sid, interval(base))
	fake.Set(base.Add(20 * time.Minute))
	w.awaitWakeID(t, fake, 10*time.Millisecond, "A's re-wake of "+sid, rewakeID)
	a.stop()

	successor := clocktest.New(base.Add(40 * time.Minute))
	b := w.markedOwner(t, "fanout-b", successor, time.Hour, nil)
	again := b.proxy.RecordPublishes(ownerLane)
	awaitWithin(t, 10*time.Second, successor, 10*time.Millisecond, "B's re-wake of "+sid+" in the same interval", func() ([]string, bool) {
		ids := publishedIDs(t, again)
		return ids, slices.Contains(ids, rewakeID)
	})
	time.Sleep(500 * time.Millisecond)
	var got []string
	for _, s := range w.wakesOf(t, sid) {
		got = append(got, s.id)
	}
	if want := []string{copyID, rewakeID}; !slices.Equal(got, want) {
		t.Errorf("the owner's lane holds the wakes %q of %s, want each wake once, %q", got, sid, want)
	}
}

// publishedIDs are the Nats-Msg-Id of each publish r recorded, in order.
func publishedIDs(t *testing.T, r *testnats.RecordedPublishes) []string {
	t.Helper()
	var out []string
	for _, p := range r.Publishes() {
		for _, line := range strings.Split(string(p.Header), "\r\n") {
			if id, ok := strings.CutPrefix(line, jetstream.MsgIDHeader+":"); ok {
				out = append(out, strings.TrimSpace(id))
			}
		}
	}
	return out
}

// countOf is how many of ids are id.
func countOf(ids []string, id string) int {
	n := 0
	for _, i := range ids {
		if i == id {
			n++
		}
	}
	return n
}
