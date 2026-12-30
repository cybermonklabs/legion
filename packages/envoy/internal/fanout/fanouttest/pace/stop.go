package pace

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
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

// stopper is the process that takes the slices of a replica that has to end.
const stopper = "fanout-pace-stop"

const (
	// takeWithin is how long a replica whose slices were taken may go on before it is stopped without a record.
	// It writes each slice's place once a second.
	takeWithin = 20 * time.Second
	// signalWithin is how much later than the replica beside it this process can get the signal that ends both
	// their containers.
	signalWithin = 5 * time.Second
)

// signalOf is the signal that ended ctx, if one did.
func signalOf(ctx context.Context) (*Signal, bool) {
	var signal Signal
	if ctx.Err() == nil || !errors.As(context.Cause(ctx), &signal) {
		return nil, false
	}
	return &signal, true
}

// endReplica ends the replica of a play once ctx has: after a signal so that it leaves its record, and otherwise
// at once. The load has to go on until ended, since a slice that reads nothing new writes no place, and only by
// that write learns that it was taken.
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

// noteStop says in the record why the replica did not reach the run's end, and when it ended. began is when it
// was started. A signal's stop is no failure of the replica, whose container can get the same signal.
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
	if stopped == nil {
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
