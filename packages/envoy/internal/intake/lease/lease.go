// Package lease keeps each intake loop to one process. Its state value records
// the holder and deadline; an expired value is replaced by compare-and-swap.
package lease

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
)

func Key(name string) string { return "lease." + name }

// Config describes one process's lease. State must be opened on the processor's
// client with stream message reads enabled. Holder must identify this process.
type Config struct {
	State  bus.KeyValue
	Name   string
	Holder string
	Term   time.Duration
	Clock  clock.Clock
}

type value struct {
	Holder   string    `json:"holder"`
	Deadline time.Time `json:"deadline"`
}

// Lease serializes this process's takes and renewals of one loop's lease.
type Lease struct {
	config   Config
	mu       sync.Mutex
	revision uint64
	deadline time.Time
}

func New(config Config) (*Lease, error) {
	if config.State.Legacy() == nil || config.Name == "" || config.Holder == "" || config.Term <= 0 {
		return nil, errors.New("intake lease: state, name, holder and a positive term are required")
	}
	if config.Clock == nil {
		config.Clock = clock.Real()
	}
	return &Lease{config: config}, nil
}

// Take acquires an absent or expired lease, or renews this instance's live
// lease. Even two instances with the same holder name cannot renew each other.
func (l *Lease) Take(ctx context.Context) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.take(ctx, false)
}

func (l *Lease) take(ctx context.Context, renewing bool) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, cancellationError(ctx, err)
	}
	now := l.config.Clock.Now()
	if renewing && (l.revision == 0 || !now.Before(l.deadline)) {
		return false, nil
	}
	entry, answered, err := bus.Bounded(ctx, nil, func() (nats.KeyValueEntry, error) {
		return l.config.State.Get(Key(l.config.Name))
	})
	if !answered {
		return false, cancellationError(ctx, err)
	}
	var last uint64
	if err == nil {
		var current value
		if err := json.Unmarshal(entry.Value(), &current); err != nil {
			return false, fmt.Errorf("intake lease: decode %s: %w", Key(l.config.Name), err)
		}
		last = entry.Revision()
		own := current.Holder == l.config.Holder && last == l.revision
		if (renewing && !own) || (!own && now.Before(current.Deadline)) {
			return false, nil
		}
	} else if !errors.Is(err, nats.ErrKeyNotFound) {
		return false, err
	} else if renewing {
		return false, nil
	}
	deadline := now.Add(l.config.Term)
	data, err := json.Marshal(value{Holder: l.config.Holder, Deadline: deadline})
	if err != nil {
		return false, err
	}
	var revision uint64
	revision, answered, err = bus.Bounded(ctx, l.config.State.Conn(), func() (uint64, error) {
		if err := ctx.Err(); err != nil {
			return 0, cancellationError(ctx, err)
		}
		if last == 0 {
			written, err := l.config.State.CreateWithin(ctx, Key(l.config.Name), data)
			return written, cancellationError(ctx, err)
		}
		written, err := l.config.State.UpdateWithin(ctx, Key(l.config.Name), data, last)
		return written, cancellationError(ctx, err)
	})
	if !answered {
		return false, cancellationError(ctx, err)
	}
	if errors.Is(err, nats.ErrKeyExists) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	// Use the deadline chosen before the write, never a later local time.
	l.revision, l.deadline = revision, deadline
	return l.config.Clock.Now().Before(deadline), nil
}

var errWorkFinished = errors.New("intake lease: work finished")

// Only context-generated cancellations carry completion's marker: ctx's error as
// the lease reads it, and a write's answer read against ctx on the write's own
// goroutine as the write returns it, before Bounded can hand it on. The bus
// sends that write under ctx and answers a send whose context ended with that
// context's bare error, so such an answer, once ctx has ended, is the write's
// report of ctx's end. Any other answered storage error, even context.Canceled
// given while ctx was live, must never pass through here.
func cancellationError(ctx context.Context, err error) error {
	if err == context.Canceled && context.Cause(ctx) == errWorkFinished {
		return errWorkFinished
	}
	return err
}

// Run takes the lease and runs work under it, renewing every third of its term.
// Loss, an expired renewal or a failed renewal cancels work before returning.
// Completion cancels the renewal without adding that cancellation to work's result.
// Work must pass its context into every operation it starts.
func (l *Lease) Run(ctx context.Context, work func(context.Context) error) (bool, error) {
	taken, err := l.Take(ctx)
	if err != nil || !taken {
		return taken, err
	}
	running, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	l.mu.Lock()
	deadline := l.deadline
	l.mu.Unlock()
	expiry := l.config.Clock.AfterFunc(max(0, deadline.Sub(l.config.Clock.Now())), func() { cancel(nil) })
	defer expiry.Stop()
	done := make(chan error, 1)
	go func() {
		for {
			if err := l.config.Clock.Sleep(running, l.config.Term/3); err != nil {
				done <- cancellationError(running, err)
				return
			}
			l.mu.Lock()
			renewed, err := l.take(running, true)
			deadline := l.deadline
			l.mu.Unlock()
			if err != nil || !renewed {
				cancel(nil)
				if err == nil {
					err = errors.New("intake lease: lost " + Key(l.config.Name))
				}
				done <- err
				return
			}
			expiry.ResetAt(deadline)
		}
	}()
	err = work(running)
	cancel(errWorkFinished)
	renewalErr := <-done
	if renewalErr == errWorkFinished {
		renewalErr = nil
	}
	return true, errors.Join(err, renewalErr)
}

// Release expires only the revision this instance holds. A successor's lease
// is never released, and the next take does not need to read a delete marker.
func (l *Lease) Release(ctx context.Context) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.revision == 0 {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	data, err := json.Marshal(value{Deadline: l.config.Clock.Now()})
	if err != nil {
		return err
	}
	last := l.revision
	_, _, err = bus.Bounded(ctx, l.config.State.Conn(), func() (uint64, error) {
		return l.config.State.UpdateWithin(ctx, Key(l.config.Name), data, last)
	})
	if errors.Is(err, nats.ErrKeyExists) {
		err = nil
	}
	if err == nil {
		l.revision = 0
	}
	return err
}
