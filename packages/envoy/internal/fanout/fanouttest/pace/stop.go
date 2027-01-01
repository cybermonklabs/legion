package pace

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/fanouttest"
)

// Signal is one that this process got, and when. As the cause of a run's end it is a stop by hand: a
// person's signal cannot be told from that of a machine that shuts down.
type Signal struct {
	Name string    `json:"name"`
	At   time.Time `json:"at"`
}

func (s Signal) Error() string {
	return fmt.Sprintf("stopped by hand, by the signal %q at %s", s.Name, s.At.UTC().Format(time.RFC3339))
}

const stopper = "fanout-pace-stop"

const (
	takeWithin   = 20 * time.Second
	signalWithin = 5 * time.Second
)

func signalOf(ctx context.Context) (*Signal, bool) {
	var signal Signal
	if ctx.Err() == nil || !errors.As(context.Cause(ctx), &signal) {
		return nil, false
	}
	return &signal, true
}

func endReplica(ctx context.Context, urls []string, ended <-chan struct{}, stop func()) {
	defer stop()
	if _, byHand := signalOf(ctx); !byHand {
		return
	}
	taking, done := context.WithTimeout(context.WithoutCancel(ctx), takeWithin)
	defer done()
	if fanouttest.TakeSlices(taking, urls, stopper) != nil {
		return
	}
	select {
	case <-ended:
	case <-taking.Done():
	}
}

func (r *Result) noteStop(ctx context.Context, began, ended time.Time, plan fanouttest.ReplicaConfig, end, load error) {
	failed := r.Replica.ExitCode > 0
	if failed {
		select {
		case <-ctx.Done():
		case <-time.After(signalWithin):
		}
	}
	if r.Run.Started.IsZero() {
		r.Run.Started, r.Run.TimesFrom = began, plan.TimesFrom
	}
	if r.Run.Stopped != "" {
		return
	}
	stopped := end
	if endedItself := errors.Is(load, context.Canceled) && ctx.Err() == nil; stopped == nil && !endedItself {
		stopped = load
	}
	whole := len(r.Run.Slices) > 0 && !slices.ContainsFunc(r.Run.Slices, func(s fanouttest.SliceRun) bool { return !s.Done })
	if signal, byHand := signalOf(ctx); byHand && !whole {
		r.Signal, stopped = signal, *signal
		if failed {
			r.Replica.ExitCode = 0
		}
	}
	if stopped != nil {
		r.Run.Stopped, r.Run.StoppedOutside = stopped.Error(), ended
	}
}
