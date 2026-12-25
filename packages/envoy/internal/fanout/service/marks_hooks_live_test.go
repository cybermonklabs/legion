//go:build natslive

package service_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/service"
	"github.com/sjawhar/envoy/internal/testwait"
)

// testHooks are a test's registrations of each of the four hooks, by name.
var testHooks = []struct {
	name     string
	register func(s *service.Service) error
}{
	{"RegisterStandingMark", func(s *service.Service) error {
		return s.RegisterStandingMark(func() ([]service.StandingMark, error) { return nil, nil })
	}},
	{"RegisterMoveBack", func(s *service.Service) error {
		return s.RegisterMoveBack(func(context.Context, []byte, service.MoveOps) ([]byte, error) { return nil, nil })
	}},
	{"RegisterRetireEnd", func(s *service.Service) error {
		return s.RegisterRetireEnd(func(context.Context, string) (bool, error) { return true, nil })
	}},
	{"RegisterBatchBoundReached", func(s *service.Service) error { return s.RegisterBatchBoundReached(func(string) {}) }},
}

// programOptions are holder's options as the program builds them (service.ProgramOptions), with the
// world's settings and its contention and pass intervals, so a test waits no longer than the
// world's own replicas do.
func (w *marksWorld) programOptions(holder string) service.Options {
	world := w.marksOptions(holder)
	opts := service.ProgramOptions(world.Settings, nil, nil)
	opts.ContendEvery, opts.AuthorityPassEvery = world.ContendEvery, world.AuthorityPassEvery
	return opts
}

// The service the program builds registers each of the four hooks itself before its first
// partition activates, whatever ENVOY_FANOUT_MARKS reads: a test's registration of any of them
// afterwards is a second one, which answers ErrHookRegistered and stops the service, and the
// service that registers its own runs its partitions with no registration failing. Part (2)'s
// batch bound reaches the session's partition through the service's hook: a mark whose record
// write is held past the bound is settled with no answer once the write lands, and the owner's
// retry of the same N is answered applied.
func TestTheMarkHooksAreRegisteredBeforeTheFirstActivation(t *testing.T) {
	t.Parallel()
	t.Run("the program's options register every hook", func(t *testing.T) {
		w := startMarksWorld(t, 1, fanouttest.Options{})
		for _, off := range []bool{true, false} {
			for _, hook := range testHooks {
				opts := w.programOptions("replica-a")
				opts.Settings.Marks = !off
				r := w.run(t, 0, opts, nil)
				err := hook.register(r.Service)
				if !errors.Is(err, service.ErrHookRegistered) || !strings.Contains(err.Error(), "a second time") {
					t.Fatalf("with ENVOY_FANOUT_MARKS on %t the test's %s answered %v, want ErrHookRegistered for a second registration", !off, hook.name, err)
				}
				testwait.Receive(t, "the service to stop at the test's "+hook.name, r.Done())
				if err := r.Err(); !errors.Is(err, service.ErrHookRegistered) {
					t.Fatalf("the service stopped with %v at the test's %s, want ErrHookRegistered", err, hook.name)
				}
				r.drain(t)
			}
		}
		r := w.run(t, 0, w.programOptions("replica-a"), nil)
		w.awaitOwned(t, r.Service, "the replica of the program's options to run partition 0")
		if _, err := r.StandingMarks(); err != nil {
			t.Fatalf("the replica's standing-mark reader answered %v", err)
		}
		select {
		case <-r.Done():
			t.Fatalf("the replica of the program's options stopped: %v", r.Err())
		case <-time.After(time.Second):
		}
	})

	t.Run("a batch bound reaches the session's partition", func(t *testing.T) {
		w := startMarksWorld(t, 1, fanouttest.Options{})
		sid := w.sessionIn(t, "ses_hook_bound", 0)
		c := w.owned(t, sid, ctxN(1), 1)
		hooks := fanouttest.NewMarkHooks()
		caller := newTurnCaller()
		opts := w.marksOptions("replica-a")
		opts.Settings.Batch = 4
		opts.AuthorityPassEvery = 1000 * time.Hour
		opts.HoldHooks.Turn = caller.turn
		opts.Marks.TestHooks = &service.MarksTestHooks{Writes: hooks.Hooks()}
		r := w.run(t, 0, opts, nil)
		w.awaitGate(t, r, caller)
		w.awaitRegistered(t, c)
		w.awaitCheckpoint(t, 0, w.lastSeq(t))

		hold := hooks.HoldRecordWrite(sid)
		id, mark := w.mark(t, sid, 1, 1)
		testwait.Receive(t, "the mark's record put to be held", hold.Held())
		var last uint64
		for range 6 {
			last = w.directMail(t, sid)
		}
		w.awaitCheckpoint(t, 0, mark)
		hold.Release()
		w.awaitRecord(t, sid, 1)
		w.awaitCheckpoint(t, 0, last)
		w.requireNoAnswer(t, "the mark the batch bound settled", sid, id, 3*time.Second)
		retry, _ := w.mark(t, sid, 1, 1)
		if a := w.awaitAnswer(t, sid, retry); a.Applied == nil {
			t.Fatalf("the owner's retry of N 1 is answered %+v, want applied", a)
		}
	})
}
