package searchcorpus

import (
	"context"
	"encoding/binary"
	"fmt"
	"os"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Clock is the database's clock as a write sees it.
type Clock interface {
	// Past returns once the database's clock reads later than at.
	Past(ctx context.Context, database *store.Store, at time.Time) error
	// Tick comes before each write, so no two writes read one time from the database's clock.
	Tick(ctx context.Context, database *store.Store) error
}

// WaitClock is the real clock of a test's server: Past waits for it, and Tick needs nothing, since
// the clock moves between any two writes.
type WaitClock struct{}

// clockPoll is how long WaitClock waits between reads of the database's clock.
const clockPoll = time.Millisecond

func (WaitClock) Past(ctx context.Context, database *store.Store, at time.Time) error {
	for {
		past, read, err := databasePast(ctx, database, at)
		if err != nil || past {
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the database's clock, at %s, did not pass %s: %w", read.Format(time.RFC3339Nano), at.Format(time.RFC3339Nano), ctx.Err())
		case <-time.After(clockPoll):
		}
	}
}

func (WaitClock) Tick(context.Context, *store.Store) error { return nil }

// SteppedClockEnv names the file a stepped clock moves (bazel/postgres/fixed_clock.c): the
// microseconds past FIXED_CLOCK that the server's clock reads, a little-endian int64.
// postgres_snapshot's stepped_clock gives it to the action's servers and builder.
const SteppedClockEnv = "FIXED_CLOCK_STEP"

// TickStep is how far a stepped clock's Tick moves it.
const TickStep = time.Millisecond

// SteppedClock is the fixed clock of a snapshot action's server, which moves only when the
// builder writes its file, so each build dates its rows alike.
type SteppedClock struct {
	file *os.File
	// fixed is the time the file's zero reads, FIXED_CLOCK; past is what the file holds.
	fixed time.Time
	past  time.Duration
}

// OpenSteppedClock opens the stepped clock whose file SteppedClockEnv names and which reads fixed
// at zero.
func OpenSteppedClock(fixed time.Time) (*SteppedClock, error) {
	path := os.Getenv(SteppedClockEnv)
	if path == "" {
		return nil, fmt.Errorf("%s is not set: the snapshot's rule gives it only with stepped_clock = True", SteppedClockEnv)
	}
	file, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return nil, fmt.Errorf("open the stepped clock's file: %w", err)
	}
	return &SteppedClock{file: file, fixed: fixed}, nil
}

func (c *SteppedClock) step(ctx context.Context, database *store.Store, to time.Duration) error {
	var raw [8]byte
	binary.LittleEndian.PutUint64(raw[:], uint64(to.Microseconds()))
	if _, err := c.file.WriteAt(raw[:], 0); err != nil {
		return fmt.Errorf("move the stepped clock: %w", err)
	}
	c.past = to
	want := c.fixed.Add(to)
	var read time.Time
	if err := database.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&read); err != nil {
		return fmt.Errorf("read the database's clock after a step: %w", err)
	}
	if !read.Equal(want) {
		return fmt.Errorf("the stepped clock moved to %s, but the database's clock reads %s: its server does not read %s", want.Format(time.RFC3339Nano), read.Format(time.RFC3339Nano), SteppedClockEnv)
	}
	return nil
}

func (c *SteppedClock) Past(ctx context.Context, database *store.Store, at time.Time) error {
	to := at.Sub(c.fixed).Truncate(time.Microsecond) + time.Microsecond
	if to <= c.past {
		return nil
	}
	return c.step(ctx, database, to)
}

func (c *SteppedClock) Tick(ctx context.Context, database *store.Store) error {
	return c.step(ctx, database, c.past+TickStep)
}

// databasePast reads whether the database's clock is later than at, and the clock it read.
func databasePast(ctx context.Context, database *store.Store, at time.Time) (bool, time.Time, error) {
	var read time.Time
	var past bool
	if err := database.Pool.QueryRow(ctx, `select clock, clock > $1 from clock_timestamp() as database_clock(clock)`, at).Scan(&read, &past); err != nil {
		return false, read, fmt.Errorf("read the database's clock: %w", err)
	}
	return past, read, nil
}
