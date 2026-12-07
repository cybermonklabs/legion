// Package lease is the NATS lease that keeps one of the processor's loops to one process at a
// time: the held records' timer, the reconcile and each hook's sweep (R7 and R12 of
// dispatch://INFRA-8421). A lease is the key lease.<name> of envoy_intake_state, whose value
// holds its holder and its deadline; the holder renews it before the deadline, and another
// process takes a lease whose deadline has passed by compare-and-swap on the key's revision.
package lease

import (
	"context"
	"errors"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock"
)

// errNotBuilt is what each call answers until the lease is built.
var errNotBuilt = errors.New("intake lease: not built")

// Key is the key of the lease name in envoy_intake_state.
func Key(name string) string { return "lease." + name }

// Config is one lease as one process holds it.
type Config struct {
	// State is the bucket envoy_intake_state, opened, never made.
	State nats.KeyValue
	// Name is the loop the lease keeps to one process, such as "held", "reconcile" or
	// "sweep.<hook>".
	Name string
	// Holder names this process, as its value records it.
	Holder string
	// Term is how long after a take or a renewal the lease's deadline lies.
	Term time.Duration
	// Clock is the clock the deadline is read and written on.
	Clock clock.Clock
}

// Lease is one process's hold of one loop's lease.
type Lease struct{}

// New is the lease config describes, not yet taken.
func New(config Config) (*Lease, error) { return nil, errNotBuilt }

// Take takes the lease where no process holds it or its holder's deadline has passed, or renews
// it where this process holds it, and reports whether this process holds it now.
func (l *Lease) Take(ctx context.Context) (bool, error) { return false, errNotBuilt }

// Release gives the lease up where this process holds it.
func (l *Lease) Release(ctx context.Context) error { return errNotBuilt }
