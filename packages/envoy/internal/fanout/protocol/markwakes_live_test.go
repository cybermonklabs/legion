//go:build natslive

// A marked session's wakes and the age of its oldest unhandled copy: the copy wake, the re-wake
// each interval while a copy waits, the lapse wake when its presence lapses by age or by a marker,
// and after an activation the age read that the handled position and the oldest waiting copy
// settle.

package protocol_test

import (
	"fmt"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// markP is the position of the source of every standing record markRecord(…, 9, …) makes.
var markP = protocol.Position{StreamID: streamA, Seq: 9}

// wakeRun is a partition whose ses_a, of context c1, has a standing mark, and the mark wakes it owes.
type wakeRun struct {
	t     *testing.T
	p     *protocol.Partition
	wakes []protocol.Write
	seq   uint64
}

// newWakeRun is a wakeRun whose presence bucket ages a write out after maxAge.
func newWakeRun(t *testing.T, maxAge time.Duration) *wakeRun {
	p := marksPartition(t)
	p.MarksLoaded(at(0))
	setMarked(t, p, "ses_a", protocol.Standing{Record: markRecord(1, 1, 9, at(0))})
	step(t, p, registeredAt(t, 1, "ses_a", ctxID(1), 0))
	p.PresenceMaxAge(maxAge)
	return &wakeRun{t: t, p: p, seq: 10}
}

// put is a presence write of ses_a's instance at rev, stored at seconds, and remove a marker of it.
func (r *wakeRun) put(instance string, rev uint64, seconds int) {
	r.p.PresenceEntry(protocol.PresenceEntry{Key: "ses_a." + instance, Rev: rev, At: at(seconds)})
}

func (r *wakeRun) remove(instance string, rev uint64, seconds int) {
	r.p.PresenceEntry(protocol.PresenceEntry{Key: "ses_a." + instance, Rev: rev, At: at(seconds), Removed: true})
}

// copy steps a direct message to ses_a stored at seconds, and keeps the mark wakes it owes.
func (r *wakeRun) copy(seconds int) protocol.Source {
	r.t.Helper()
	r.seq++
	src := source(r.seq, contracts.AgentSubject("INFRA", "ses_a"), at(seconds))
	r.keep(step(r.t, r.p, src).Writes)
	return src
}

// tick ticks at seconds and keeps the mark wakes it owes.
func (r *wakeRun) tick(seconds int) {
	r.keep(r.p.Tick(at(seconds)))
}

func (r *wakeRun) keep(writes []protocol.Write) {
	r.wakes = append(r.wakes, writesOf(writes, protocol.WriteMarkWake)...)
}

// kinds names each mark wake kept as kind@seconds-of-OldestAt/PresenceRev.
func (r *wakeRun) kinds() []string {
	var out []string
	for _, w := range r.wakes {
		out = append(out, fmt.Sprintf("%s@%s/rev%d", w.MarkWake.WakeKind, w.MarkWake.OldestAt.Sub(t0), w.MarkWake.PresenceRev))
	}
	return out
}

// A marked session's copy owes a copy wake naming the session's oldest waiting copy, its owner and
// lane, while its presence stands; a lapse of that presence at the same lowest unhandled copy, by
// age or by a marker, owes a lapse wake carrying the newest put's sequence; one instance's removal
// while another stands owes none; a takeover after the keys aged out owes one lapse wake at the last
// put it read, or 0; with no age limit a write stands until a marker; and a lapse with no copy
// waiting, or of an unmarked session, owes nothing. A copy that waits owes a re-wake once each
// re-wake interval.
func TestAMarkedSessionOwesAWakeOnItsCopyAndAgainEachInterval(t *testing.T) {
	t.Parallel()
	const hour = 3600
	t.Run("a copy wake, a re-wake each interval, and its payload", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r := newWakeRun(t, time.Hour)
			r.put("i1", 7, 0)
			r.p.PresenceTailRead()
			r.tick(0)
			src := r.copy(60)
			r.tick(30 * 60)
			want := protocol.MarkWake{Owner: markOwner, Lane: native.OwnerWakePrefix + markOwner, OldestSeq: src.Seq, OldestAt: at(60), PresenceRev: 7, WakeKind: protocol.WakeCopy}
			if len(r.wakes) != 1 || r.wakes[0].MarkWake == nil || *r.wakes[0].MarkWake != want || r.wakes[0].Session != "ses_a" || r.wakes[0].Source != markP {
				t.Fatalf("a copy while presence stands owes mark wakes %+v, want one of ses_a at %+v carrying %+v", r.wakes, markP, want)
			}
			r.wakes = nil
			r.put("i1", 8, 30*60)
			for i, s := range []int{24*hour + 59, 24*hour + 60, 24*hour + 61, 48*hour + 60} {
				r.put("i1", uint64(10+i), s)
				r.tick(s)
			}
			if got := r.kinds(); !slices.Equal(got, []string{"rewake@1m0s/rev11", "rewake@1m0s/rev13"}) {
				t.Errorf("a waiting copy owes re-wakes %q, want one at 24h1m and one at 48h1m", got)
			}
		})
	})
	t.Run("a lapse by age at the same lowest unhandled copy", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r := newWakeRun(t, time.Hour)
			r.put("i1", 7, 0)
			r.p.PresenceTailRead()
			r.tick(0)
			r.copy(60)
			for _, s := range []int{30 * 60, hour - 1, hour, hour + 60} {
				r.tick(s)
			}
			if got := r.kinds(); !slices.Equal(got, []string{"copy@1m0s/rev7", "lapse@1m0s/rev7"}) {
				t.Errorf("the mark wakes are %q, want the copy wake, then one lapse wake once the write is an hour old", got)
			}
		})
	})
	t.Run("a lapse by a delete marker", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r := newWakeRun(t, time.Hour)
			r.put("i1", 7, 0)
			r.p.PresenceTailRead()
			r.tick(0)
			r.copy(60)
			r.tick(120)
			r.remove("i1", 8, 130)
			r.tick(140)
			r.tick(150)
			if got := r.kinds(); !slices.Equal(got, []string{"copy@1m0s/rev7", "lapse@1m0s/rev7"}) {
				t.Errorf("the mark wakes are %q, want the copy wake, then one lapse wake carrying the put's sequence, not the marker's", got)
			}
		})
	})
	t.Run("one instance removed while another stands", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r := newWakeRun(t, time.Hour)
			r.put("i1", 7, 0)
			r.put("i2", 8, 30)
			r.p.PresenceTailRead()
			r.tick(0)
			r.copy(60)
			r.remove("i1", 9, 100)
			r.tick(200)
			r.tick(hour)
			if got := r.kinds(); !slices.Equal(got, []string{"copy@1m0s/rev8"}) {
				t.Errorf("the mark wakes are %q, want the copy wake alone while i2 stands", got)
			}
			r.tick(hour + 30)
			if got := r.kinds(); !slices.Equal(got, []string{"copy@1m0s/rev8", "lapse@1m0s/rev8"}) {
				t.Errorf("once i2 is an hour old the mark wakes are %q, want a lapse wake", got)
			}
		})
	})
	for _, row := range []struct {
		name string
		read bool
		want string
	}{
		{"a takeover after the keys aged out, at the last put it read", true, "lapse@10s/rev7"},
		{"a takeover after the keys aged out, having read no put", false, "lapse@10s/rev0"},
	} {
		t.Run(row.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newWakeRun(t, time.Hour)
				if row.read {
					r.put("i1", 7, 0)
				}
				key := protocol.ContextKey{Session: "ses_a", Context: ctxID(1)}
				r.p.HandledPosition(key, 30)
				r.p.OldestWaiting(key, protocol.WaitingCopy{Seq: 40, StoredAt: at(10)})
				r.p.PresenceTailRead()
				r.tick(5 * hour)
				r.tick(5*hour + 60)
				if got := r.kinds(); !slices.Equal(got, []string{row.want}) {
					t.Errorf("the mark wakes are %q, want one %s", got, row.want)
				}
			})
		})
	}
	t.Run("with no age limit a write stands until a marker", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r := newWakeRun(t, 0)
			r.put("i1", 7, 0)
			r.p.PresenceTailRead()
			r.tick(0)
			r.copy(60)
			for _, s := range []int{hour, 100 * hour, 1000 * hour} {
				r.tick(s)
			}
			for _, w := range r.wakes {
				if w.MarkWake.WakeKind == protocol.WakeLapse {
					t.Fatalf("a write with no age limit lapsed: %+v", w.MarkWake)
				}
			}
			r.remove("i1", 8, 1000*hour+1)
			r.tick(1000*hour + 2)
			if last := r.wakes[len(r.wakes)-1].MarkWake; last.WakeKind != protocol.WakeLapse || last.PresenceRev != 7 {
				t.Errorf("after the marker the last mark wake is %+v, want a lapse wake at revision 7", last)
			}
		})
	})
	t.Run("a lapse with no copy waiting, or of an unmarked session", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r := newWakeRun(t, time.Hour)
			step(t, r.p, registeredAt(t, 2, "ses_b", ctxID(2), 0))
			r.put("i1", 7, 0)
			r.p.PresenceEntry(protocol.PresenceEntry{Key: "ses_b.i1", Rev: 8, At: at(0)})
			r.p.PresenceTailRead()
			r.tick(0)
			r.seq++
			r.keep(step(t, r.p, source(r.seq, contracts.AgentSubject("INFRA", "ses_b"), at(60))).Writes)
			for _, s := range []int{30 * 60, hour, 2 * hour} {
				r.tick(s)
			}
			if len(r.wakes) != 0 {
				t.Errorf("the lapses owe mark wakes %+v, want none", r.wakes)
			}
		})
	})
}

// copyAgeOf is CopyAges' answer for sid at now, and whether it names sid.
func copyAgeOf(p *protocol.Partition, sid string, now time.Time) (protocol.CopyAge, bool) {
	for _, age := range p.CopyAges(now) {
		if age.Session == sid {
			return age, true
		}
	}
	return protocol.CopyAge{}, false
}

// After an activation, the age read of each session marked then is pending, its age counted from
// the activation, whatever copy is decided meanwhile; a session marked later, and an unmarked one,
// have no pending read.
func TestAPendingAgeReadCountsFromActivation(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		p := marksPartition(t)
		step(t, p, registeredAt(t, 1, "ses_a", ctxID(1), 0))
		step(t, p, registeredAt(t, 2, "ses_a", ctxID(2), 0))
		step(t, p, registeredAt(t, 3, "ses_b", ctxID(3), 0))
		step(t, p, registeredAt(t, 4, "ses_c", ctxID(4), 0))
		setMarked(t, p, "ses_a", protocol.Standing{Record: markRecord(1, 1, 9, hours(0))})
		p.MarksLoaded(hours(1))
		if got, ok := copyAgeOf(p, "ses_a", hours(2.5)); !ok || !got.Pending || got.Age != 90*time.Minute {
			t.Errorf("ses_a's age at 2.5h = %+v (%t), want a pending read of age 90m, counted from the activation at 1h", got, ok)
		}
		if got, ok := copyAgeOf(p, "ses_b", hours(2.5)); ok {
			t.Errorf("unmarked ses_b's age = %+v, want none", got)
		}
		step(t, p, source(5, contracts.AgentSubject("INFRA", "ses_a"), hours(2)))
		if got, ok := copyAgeOf(p, "ses_a", hours(3)); !ok || !got.Pending || got.Age != 2*time.Hour {
			t.Errorf("ses_a's age at 3h after a copy at 2h = %+v (%t), want a pending read of age 2h", got, ok)
		}
		setMarked(t, p, "ses_c", protocol.Standing{Record: markRecord(1, 1, 9, hours(3))})
		if got, ok := copyAgeOf(p, "ses_c", hours(4)); !ok || got.Pending || got.Waiting || got.Age != 0 {
			t.Errorf("ses_c, marked after the activation, has the age %+v (%t), want no pending read and no copy waiting", got, ok)
		}
	})
}

// The age read settles once every registered context of the session has its handled position and
// its oldest waiting copy; then the age is the oldest copy's, a waiting copy owes a re-wake at once,
// a later decided copy does not replace an older waiting copy, and a handled position at or past a
// waiting copy's sequence clears it.
func TestTheOldestWaitingReadSettlesThePendingAge(t *testing.T) {
	t.Parallel()
	c1 := protocol.ContextKey{Session: "ses_a", Context: ctxID(1)}
	c2 := protocol.ContextKey{Session: "ses_a", Context: ctxID(2)}
	start := func(t *testing.T) *protocol.Partition {
		p := marksPartition(t)
		step(t, p, registeredAt(t, 1, "ses_a", ctxID(1), 0))
		step(t, p, registeredAt(t, 2, "ses_a", ctxID(2), 0))
		setMarked(t, p, "ses_a", protocol.Standing{Record: markRecord(1, 1, 9, hours(0))})
		p.MarksLoaded(hours(10))
		return p
	}
	now := hours(12)
	t.Run("a waiting copy 61 minutes old", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			p := start(t)
			p.HandledPosition(c1, 5)
			p.OldestWaiting(c1, protocol.WaitingCopy{Seq: 6, StoredAt: now.Add(-61 * time.Minute)})
			if got, _ := copyAgeOf(p, "ses_a", now); !got.Pending || got.Age != 2*time.Hour {
				t.Errorf("with c2 read for neither input the age = %+v, want pending, 2h from the activation", got)
			}
			p.HandledPosition(c2, 7)
			if got, _ := copyAgeOf(p, "ses_a", now); !got.Pending || got.Age != 2*time.Hour {
				t.Errorf("with c2's handled position alone the age = %+v, want still pending, 2h from the activation", got)
			}
			p.OldestWaiting(c2, protocol.NoneWaiting{})
			if got, _ := copyAgeOf(p, "ses_a", now); got.Pending || !got.Waiting || got.Age != 61*time.Minute {
				t.Errorf("once both contexts are read the age = %+v, want settled at 61m", got)
			}
			wakes := writesOf(p.Tick(now), protocol.WriteMarkWake)
			if len(wakes) != 1 || wakes[0].MarkWake.WakeKind != protocol.WakeRewake || wakes[0].MarkWake.OldestSeq != 6 || !wakes[0].MarkWake.OldestAt.Equal(now.Add(-61*time.Minute)) {
				t.Fatalf("the tick owes mark wakes %+v, want one re-wake of the copy at 6", wakes)
			}
			decided := step(t, p, source(50, contracts.AgentSubject("INFRA", "ses_a"), now.Add(time.Minute)))
			if wakes := writesOf(decided.Writes, protocol.WriteMarkWake); len(wakes) != 1 || wakes[0].MarkWake.OldestSeq != 6 {
				t.Errorf("a later copy owes mark wakes %+v, want one naming the older waiting copy at 6", wakes)
			}
			if got, _ := copyAgeOf(p, "ses_a", now.Add(2*time.Minute)); got.Age != 63*time.Minute {
				t.Errorf("after a later decided copy the age = %+v, want the waiting copy's 63m", got)
			}
			p.HandledPosition(c1, 6)
			if got, _ := copyAgeOf(p, "ses_a", now.Add(2*time.Minute)); !got.Waiting || got.Age != time.Minute {
				t.Errorf("once c1 handled the waiting copy the age = %+v, want the decided copy's 1m", got)
			}
			p.HandledPosition(c1, 9)
			if got, _ := copyAgeOf(p, "ses_a", now.Add(2*time.Minute)); !got.Waiting || got.Age != time.Minute {
				t.Errorf("with c2's copy of the later source still waiting the age = %+v, want 1m", got)
			}
			p.HandledPosition(c2, 9)
			if got, _ := copyAgeOf(p, "ses_a", now.Add(2*time.Minute)); got.Waiting || got.Age != 0 {
				t.Errorf("once both contexts handled past every position the core knew at the copy's decision the age = %+v, want none waiting", got)
			}
		})
	})
	t.Run("none waiting in either context", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			p := start(t)
			for _, key := range []protocol.ContextKey{c1, c2} {
				p.HandledPosition(key, 5)
				p.OldestWaiting(key, protocol.NoneWaiting{})
			}
			if got, _ := copyAgeOf(p, "ses_a", now); got.Pending || got.Waiting || got.Age != 0 {
				t.Errorf("with none waiting the age = %+v, want settled with none", got)
			}
			if wakes := writesOf(p.Tick(now), protocol.WriteMarkWake); len(wakes) != 0 {
				t.Errorf("with none waiting the tick owes mark wakes %+v, want none", wakes)
			}
		})
	})
}
