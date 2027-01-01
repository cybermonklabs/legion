//go:build natslive && unix

package slice

import (
	"errors"
	"reflect"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/copywrite"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/look"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/route"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

// twoClocks moves each of a process's two clocks ahead by itself.
type twoClocks struct{ wall, run atomic.Int64 }

func (c *twoClocks) now() moment {
	now := clockNow()
	return moment{wall: now.wall.Add(time.Duration(c.wall.Load())), run: now.run + time.Duration(c.run.Load())}
}

// gate holds each gap of stood_still until it is opened, and tells each one that arrives.
type gate struct {
	Writer
	came, open chan struct{}
}

func newGate() gate { return gate{came: make(chan struct{}, 16), open: make(chan struct{})} }

func (g gate) Send(c route.Copy, m route.Message, done func(copywrite.Result)) {
	gap, err := native.DecodeFanoutGap(c.Body)
	if c.Kind != native.SessionLiveGap || err != nil || gap.Reason != native.FanoutGapStoodStill {
		g.Writer.Send(c, m, done)
		return
	}
	g.came <- struct{}{}
	go func() {
		<-g.open
		g.Writer.Send(c, m, done)
	}()
}

func TestAPlaceWaitsForALookWithinHalfAnHour(t *testing.T) {
	for name, ahead := range map[string]func(*twoClocks) *atomic.Int64{
		"by_the_wall_clock":  func(c *twoClocks) *atomic.Int64 { return &c.wall },
		"by_the_running_one": func(c *twoClocks) *atomic.Int64 { return &c.run },
	} {
		t.Run(name, func(t *testing.T) {
			rig := newRig(t)
			rig.servedOnce(1)
			log := rig.toldLog()
			log.leads("a", settled, nil)
			var clocks twoClocks
			run := rig.runner(log.take("second"), func(cfg *Config, d *Dependencies) {
				cfg.EmptyEvery, d.Look = 10*time.Millisecond, log.look(rig.stores)
			})
			run.core.clock = clocks.now
			run.begin()
			rig.passed(rig.mail(rig.foreign(), "before the silence"))
			log.leads("a", 30*time.Second, nil)
			ahead(&clocks).Store(int64(look.LookHolds + time.Second))
			run.looksOn()
			stood := rig.place()
			keeps := func(while string) {
				run.looksOn()
				run.looksOn()
				if place := rig.place(); !reflect.DeepEqual(place, stood) {
					t.Fatalf("half an hour after the last good look, %s, a place was written %s: %+v, want %+v", name, while, place, stood)
				}
			}
			keeps("with nothing new to read")
			last := rig.mail(rig.foreign(), "in the lead's first minute")
			run.reads(last)
			keeps("after new mail")
			log.silence()
			keeps("to say why the slice stands still")
			log.leads("a", settled, nil)
			rig.passed(last)
		})
	}
}

func TestAnOverdueReadingOfTheLastWritesComesBeforeThePlace(t *testing.T) {
	rig := newRig(t)
	rig.servedOnce(1)
	session := rig.name(0)
	var clocks twoClocks
	gaps := newGate()
	run := rig.runner(rig.take("second"), func(_ *Config, d *Dependencies) {
		gaps.Writer = d.Writer
		d.Writer = gaps
	})
	run.core.clock = clocks.now
	run.begin()
	rig.passed(rig.mail(session, "before the outage"))
	const outage = 72 * time.Hour
	written := time.Now()
	rig.states.set.Store(rig.slice, written)
	rig.states.ahead.Store(int64(outage))
	clocks.wall.Store(int64(outage))
	stood := rig.place()
	last := rig.mail(rig.foreign(), "after the outage")
	testwait.Receive(t, "the gap for the place that nobody wrote", gaps.came)
	run.reads(last)
	run.looksOn()
	if place := rig.place(); !reflect.DeepEqual(place, stood) {
		t.Errorf("the place went on to %+v before the session had its gap, want %+v", place, stood)
	}
	close(gaps.open)
	rig.untilGaps(session, stoodSince(written.Add(-look.PlaceAgeSince), 0))
	rig.passed(last)
}

func TestALostPlaceIsToldAndWaitsForAGoodLook(t *testing.T) {
	rig := newRig(t)
	rig.servedOnce(1)
	session := rig.name(0)
	rig.forget(rig.placeKey())
	log := rig.toldLog()
	log.leads("a", 30*time.Second, nil)
	for _, process := range []string{"second", "third"} {
		start := log.take(process)
		if !start.lost {
			t.Fatalf("%s takes the lost place for a first start", process)
		}
		began := time.Now()
		run := log.begin(start)
		gap := testwait.Until(t, "the gap for the lost place", func() (native.FanoutGap, bool) {
			gaps := gapsOf(t, rig, session)
			if len(gaps) == 0 {
				return native.FanoutGap{}, false
			}
			return gaps[0], true
		})
		if since := began.Add(-look.PlaceUnchecked - look.PlaceAgeSince); gap.Reason != native.FanoutGapStoodStill || gap.Since > uint64(since.UnixMilli()) || gap.Since < uint64(since.Add(-time.Minute).UnixMilli()) {
			t.Errorf("a lost place gave the gap %+v, want stood_still since about %d", gap, since.UnixMilli())
		}
		last := rig.mail(rig.foreign(), "under "+process)
		run.reads(last)
		run.looksOn()
		if _, _, err := rig.states.ReadPlace(rig.ctx, rig.slice); !errors.Is(err, nats.ErrKeyNotFound) {
			t.Fatalf("in the lead's first minute %s wrote a place over the lost one: %v", process, err)
		}
		if process == "second" {
			run.stop()
			continue
		}
		log.leads("a", settled, nil)
		rig.passed(last)
	}
	if gaps := gapsOf(t, rig, session); len(gaps) != 1 {
		t.Errorf("two owners after the lost place gave the gaps %+v, want one", gaps)
	}
}

func TestTheStartGoesOnPastASessionsMarkAndNotPastAnOpenCopy(t *testing.T) {
	rig := newRig(t)
	rig.servedOnce(2)
	behind, open := rig.name(0), rig.name(1)
	owed := rig.mail(behind, "owed")
	rig.putPlace(rig.placeAt(owed))
	rig.standsBehind(behind, rig.owedMark(behind, owed))
	sending, release := make(chan struct{}, 1), make(chan struct{})
	waits := rig.mail(open, "waits for its answer")
	run := rig.runner(rig.take("second"), func(_ *Config, d *Dependencies) {
		writer := d.Writer
		d.Writer = heldUntil{Writer: writer, of: open, came: sending, release: release}
	})
	run.begin()
	testwait.Receive(t, "the copy to be under way", sending)
	last := rig.mail(rig.foreign(), "behind the open copy")
	run.reads(last)
	run.looksOn()
	run.looksOn()
	if place := rig.place(); place.LogSeq != waits-1 || place.LookSeq != waits-1 {
		t.Errorf("with message %d still owed and a session behind at %d, the place is at %d with its start at %d, want both at %d", waits, owed, place.LogSeq, place.LookSeq, waits-1)
	}
	close(release)
	rig.passed(last)
	run.looksOn()
	if place := rig.place(); place.LookSeq != last || !rig.hasMark(behind) {
		t.Fatalf("with a session still behind at %d the start is at %d, want it at message %d", owed, place.LookSeq, last)
	}
}

type heldUntil struct {
	Writer
	of      string
	came    chan<- struct{}
	release <-chan struct{}
}

func (h heldUntil) Send(c route.Copy, m route.Message, done func(copywrite.Result)) {
	if c.Session != h.of {
		h.Writer.Send(c, m, done)
		return
	}
	select {
	case h.came <- struct{}{}:
	default:
	}
	go func() {
		<-h.release
		h.Writer.Send(c, m, done)
	}()
}

func TestWhatSparesASessionItsGap(t *testing.T) {
	rig := newRig(t)
	rig.servedOnce(3)
	later, earlier, lost := rig.name(0), rig.name(1), rig.name(2)
	written := time.Now().Add(-25 * time.Hour)
	asked := stoodSince(written.Add(-look.PlaceAgeSince), 0)
	stands := func(session, reason string, since time.Duration) native.FanoutGap {
		gap := native.FanoutGap{Reason: reason, Since: uint64(written.Add(since).UnixMilli())}
		stands := rig.copies(session)[0]
		if reason == native.FanoutGapCopyMissing {
			gap.LogSeq, gap.LogTime = stands.header.LogSeq, stands.header.LogTime
		}
		rig.storedGap(session, stands.seq, gap)
		return gap
	}
	begins := stands(later, native.FanoutGapStoodStill, time.Minute-look.PlaceAgeSince)
	spares := stands(earlier, native.FanoutGapRowLost, -look.PlaceAgeSince)
	missing := stands(lost, native.FanoutGapCopyMissing, -look.PlaceAgeSince)
	want := map[string][]native.FanoutGap{later: {begins, asked}, earlier: {spares}, lost: {missing, asked}}
	for _, c := range []struct {
		process string
		age     time.Duration
		later   time.Duration
		more    bool
	}{{"second", 0, 0, false}, {"third", look.GapSpares - time.Minute, time.Second, false}, {"fourth", look.GapSpares, time.Second, true}} {
		rig.otherWritten(written.Add(c.later))
		start := rig.take(c.process)
		start.Taken, start.LogTime = time.Now(), time.Now().Add(c.age)
		run := rig.runner(start, nil)
		run.begin()
		rig.passed(rig.mail(rig.foreign(), "under "+c.process))
		run.stop()
		for session := range want {
			if c.more {
				want[session] = append(want[session], stoodSince(written.Add(c.later-look.PlaceAgeSince), 0))
			}
			if gaps := gapsOf(t, rig, session); !slices.Equal(gaps, want[session]) {
				t.Fatalf("with the gaps %s old, the %s owner leaves %s the gaps %+v, want %+v", c.age, c.process, session, gaps, want[session])
			}
		}
	}
}

func TestTheEarliestCauseGivesTheGapItsTime(t *testing.T) {
	rig := newRig(t)
	rig.servedOnce(2)
	behind, other := rig.name(0), rig.name(1)
	written := time.Now().Add(-25 * time.Hour)
	owed := rig.mail(behind, "owed")
	rig.putPlace(rig.placeAt(owed))
	mark := rig.owedMark(behind, owed)
	mark.LogAt = written.Add(-look.PlaceAgeSince - time.Hour).UnixNano()
	rig.standsBehind(behind, mark)
	rig.otherWritten(written)
	run := rig.runner(rig.take("second"), nil)
	run.begin()
	rig.untilGaps(behind, stoodSince(time.Unix(0, mark.LogAt), 0))
	rig.untilGaps(other, stoodSince(written.Add(-look.PlaceAgeSince), 0))
	rig.passed(rig.mail(rig.foreign(), "after the gaps"))
}

func TestAnAnsweredGapThatBeginsTooLateLeavesTheEarlierOneOwed(t *testing.T) {
	rig := newRig(t)
	rig.servedOnce(1)
	session := rig.name(0)
	first := time.Now().Add(-25 * time.Hour)
	older := first.Add(-time.Hour)
	rig.otherWritten(first)
	gaps := newGate()
	run := rig.runner(rig.take("second"), func(cfg *Config, d *Dependencies) {
		readsAgesOften(cfg, d)
		gaps.Writer = d.Writer
		d.Writer = gaps
	})
	run.begin()
	testwait.Receive(t, "the first gap to be under way", gaps.came)
	rig.otherWritten(older)
	run.looksOn()
	run.looksOn()
	rig.otherWritten(time.Now())
	run.looksOn()
	run.looksOn()
	close(gaps.open)
	rig.untilGaps(session, stoodSince(first.Add(-look.PlaceAgeSince), 0), stoodSince(older.Add(-look.PlaceAgeSince), 0))
	rig.passed(rig.mail(session, "after both gaps"))
}
