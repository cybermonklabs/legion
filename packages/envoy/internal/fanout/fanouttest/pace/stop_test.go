package pace

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
)

func TestOnlyASignalExcusesAReplicaThatFailed(t *testing.T) {
	for _, c := range []struct {
		name   string
		cause  error
		after  time.Duration
		slices []fanouttest.SliceRun
		exit   int
		signal bool
	}{
		{"both got the signal, the replica first", Signal{Name: "terminated"}, 2 * time.Second, nil, 0, true},
		{"nothing came", nil, 0, nil, 1, false},
		{"the run ended for another reason", errors.New("the time is over"), time.Second, nil, 1, false},
		{"the signal came after the replica's whole run", Signal{Name: "terminated"}, 0, []fanouttest.SliceRun{{Done: true}}, 1, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, end := context.WithCancelCause(t.Context())
				defer end(nil)
				if c.cause != nil {
					time.AfterFunc(c.after, func() { end(c.cause) })
				}
				r, began := Result{Replica: Replica{Beside: true, ExitCode: 1}, Run: fanouttest.ReplicaRun{Slices: c.slices}}, time.Now()
				r.noteStop(ctx, began, began.Add(time.Minute), fanouttest.ReplicaConfig{TimesFrom: 9}, errors.New("the replica exited 1"), nil)
				if r.Replica.ExitCode != c.exit || (r.Signal != nil) != c.signal || r.Run.Stopped == "" || !r.Run.StoppedOutside.Equal(began.Add(time.Minute)) || !r.Run.Started.Equal(began) || r.Run.TimesFrom != 9 {
					t.Fatalf("exit %d, signal %+v, run %+v; want exit %d, a signal %v, and the run from its start to its end", r.Replica.ExitCode, r.Signal, r.Run, c.exit, c.signal)
				}
			})
		})
	}
}

func TestARunThatWasStoppedKeepsTheReplicasOwnReason(t *testing.T) {
	ctx, end := context.WithCancelCause(t.Context())
	end(Signal{Name: "terminated"})
	r := Result{Run: fanouttest.ReplicaRun{Started: time.Now(), Stopped: "over the bound", StoppedAt: 1}}
	r.noteStop(ctx, time.Now(), time.Now(), fanouttest.ReplicaConfig{}, nil, nil)
	if r.Signal != nil || r.Run.Stopped != "over the bound" {
		t.Fatalf("a replica that had stopped itself: signal %+v, stopped for %q; want its own reason alone", r.Signal, r.Run.Stopped)
	}
}
