//go:build natslive && unix

package slice

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/look"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/state"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

// silentPlaces is the state over a connection on which no place write gets an answer.
type silentPlaces struct {
	State
	asked chan native.FanoutPlace
	end   chan struct{}
}

func (s silentPlaces) WritePlace(_ context.Context, _ int, place native.FanoutPlace, _ state.Owner) (state.Answer, error) {
	s.asked <- place
	<-s.end
	return state.Answer{}, nats.ErrTimeout
}

type followed struct {
	State
	on *atomic.Pointer[State]
}

func (f followed) WritePlace(ctx context.Context, slice int, place native.FanoutPlace, owner state.Owner) (state.Answer, error) {
	return (*f.on.Load()).WritePlace(ctx, slice, place, owner)
}

func TestLiveAMoveRefusesTheWriteThatTheOldConnectionStillHolds(t *testing.T) {
	rig := newRig(t)
	session := rig.name(0)
	rig.list(session)
	var on atomic.Pointer[State]
	silent := silentPlaces{asked: make(chan native.FanoutPlace, 1), end: make(chan struct{})}
	var old, next State = silent, rig.states
	on.Store(&old)
	run := rig.runner(rig.start("first"), func(_ *Config, d *Dependencies) { d.State = followed{rig.states, &on} })
	run.begin()
	late := testwait.Receive(t, "a place write without an answer", silent.asked)
	run.Move(func() { on.Store(&next) })
	testwait.Until(t, "the old connection to be the slice's no more", func() (bool, bool) {
		moved := on.Load() == &next
		return moved, moved
	})
	close(silent.end)
	rig.passed(rig.mail(session, "after the move"))
	if answer, err := rig.states.WritePlace(rig.ctx, rig.slice, late, run.from.Owner); err != nil || answer.Outcome != state.Refused {
		t.Errorf("the place write of the old connection, stored late: %+v %v, want a refusal", answer, err)
	}
}

func TestLiveAStandSendsNothingAndLeavesThePositions(t *testing.T) {
	rig := newRig(t)
	session := rig.name(0)
	rig.list(session)
	first := rig.mail(session, "before the stand")
	run := rig.runner(rig.start("first"), nil)
	run.begin()
	rig.passed(first)
	rig.passedCopies(session)
	stop := native.FanoutStop{Cause: native.FanoutStopHubRefused, Since: time.Now().UnixNano()}
	before := rig.place()
	run.Stand(stop)
	stood := testwait.Until(t, "the place to say why the slice stands", func() (native.FanoutPlace, bool) {
		place := rig.place()
		return place, place.Stopped != nil
	})
	if *stood.Stopped != stop || stood.LogSeq != before.LogSeq || stood.MailboxSeq != before.MailboxSeq {
		t.Errorf("the place of the stand is %+v with the stop %+v, want the stop %+v at the positions of %+v", stood, stood.Stopped, stop, before)
	}
	second := rig.mail(session, "during the stand")
	testwait.Until(t, "the slice to read on and look at its place twice more", func() (Counts, bool) {
		counts := run.Counts()
		return counts, counts.Read >= int64(second) && counts.Looks > 0
	})
	looks := run.Counts().Looks
	testwait.Until(t, "two more looks", func() (int64, bool) { now := run.Counts().Looks; return now, now >= looks+2 })
	if got := sourcesOf(rig.copies(session)); !reflect.DeepEqual(got, []uint64{first}) || rig.place().LogSeq != before.LogSeq {
		t.Errorf("a slice that stands has copied %v and its place is at %d, want %d alone and %d", got, rig.place().LogSeq, first, before.LogSeq)
	}
	run.Move(func() {})
	if place := rig.passed(second); place.Stopped != nil {
		t.Errorf("after the next move the place still says %+v", place.Stopped)
	}
	if got := sourcesOf(rig.copies(session)); !reflect.DeepEqual(got, []uint64{first, second}) {
		t.Errorf("the mailbox holds %v, want %v", got, []uint64{first, second})
	}
}

func TestLiveASliceIsGivenBackWithTheAnswersOfItsOpenWrites(t *testing.T) {
	rig := newRig(t)
	session := rig.name(0)
	rig.list(session)
	run := rig.runner(rig.start("first"), nil)
	reached, release := make(chan struct{}), make(chan struct{})
	releasing := sync.OnceFunc(func() { close(release) })
	defer releasing()
	held := rig.mail(session, "held")
	run.holds.afterCopy = func(_ string, seq uint64) {
		if seq == held {
			close(reached)
			<-release
		}
	}
	run.begin()
	testwait.Receive(t, "the copy whose answer is held", reached)
	given, end := context.WithCancel(rig.ctx)
	end()
	run.Settle(given)
	if err := run.StorePlace(given); !errors.Is(err, context.Canceled) {
		t.Fatalf("a place that had no time to be stored: %v, want the end of its time", err)
	}
	goesOn := rig.mail(session, "after a stop that failed")
	settled := make(chan struct{})
	testwait.Until(t, "the slice to read on after a stop that failed", func() (int64, bool) {
		read := run.Counts().Read
		return read, read >= int64(goesOn)
	})
	go func() {
		defer close(settled)
		run.Settle(rig.ctx)
	}()
	looks := run.Counts().Looks
	testwait.Until(t, "two looks with the answer open", func() (int64, bool) { now := run.Counts().Looks; return now, now >= looks+2 })
	select {
	case <-settled:
		t.Fatal("the slice settled while a copy had no answer")
	default:
	}
	releasing()
	testwait.Receive(t, "the slice to settle", settled)
	rest := rig.mail(session, "after the reads ended")
	if err := run.StorePlace(rig.ctx); err != nil {
		t.Fatalf("the last place: %v", err)
	}
	if err := testwait.Receive(t, "the slice to end", run.ended); !errors.Is(err, ErrGiven) {
		t.Errorf("the slice ended with %v, want %v", err, ErrGiven)
	}
	copies, place := rig.copies(session), rig.place()
	if last := copies[len(copies)-1]; place.LogSeq != last.header.LogSeq || place.LogSeq >= rest || place.MailboxSeq > last.seq {
		t.Errorf("the slice was given back at %+v, want the log place at its last copy %+v", place, last)
	}
	next := rig.runner(rig.take("second"), nil)
	next.begin()
	rig.passed(rest)
	if got, want := sourcesOf(rig.copies(session)), []uint64{held, goesOn, rest}; !reflect.DeepEqual(got, want) {
		t.Errorf("the mailbox holds %v after the handover, want %v", got, want)
	}
}

type heldLook struct {
	Look
	on *atomic.Bool
}

func (h heldLook) Place(ctx context.Context, place look.Place) (look.Look, error) {
	if h.on.Load() {
		<-ctx.Done()
		return look.Look{}, ctx.Err()
	}
	return h.Look.Place(ctx, place)
}

func TestLiveASliceIsGivenBackInTimeWhereItsLastLookTakesLong(t *testing.T) {
	rig := newRig(t)
	session := rig.name(0)
	rig.list(session)
	first := rig.mail(session, "before the slow look")
	var slow atomic.Bool
	run := rig.runner(rig.start("first"), func(_ *Config, d *Dependencies) { d.Look = heldLook{d.Look, &slow} })
	run.begin()
	rig.passed(first)
	slow.Store(true)
	second := rig.mail(session, "during the slow look")
	testwait.Until(t, "the second copy", func() (int, bool) { made := rig.madeOf(session, second); return made, made == 1 })
	run.Settle(rig.ctx)
	ctx, end := context.WithTimeout(rig.ctx, 2*time.Second)
	defer end()
	if err := run.StorePlace(ctx); err != nil {
		t.Fatalf("with a look that does not end: %v, want the slice given back", err)
	}
	if place := rig.place(); place.LogSeq != first {
		t.Errorf("the slice was given back at %d, want the place %d of its last look", place.LogSeq, first)
	}
	next := rig.runner(rig.take("second"), nil)
	next.begin()
	rig.passed(second)
	if got, want := sourcesOf(rig.copies(session)), []uint64{first, second}; !reflect.DeepEqual(got, want) {
		t.Errorf("the mailbox holds %v after the handover, want %v", got, want)
	}
}
