package outbox

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTakeOverTimes times a standby's take of the publisher hold: from the start of the holder's
// Release, and from the moment the hold of a holder that stopped renewing lapses.
func TestTakeOverTimes(t *testing.T) {
	rounds, err := strconv.Atoi(os.Getenv("TAKEOVER_ROUNDS"))
	if err != nil {
		t.Skip("TAKEOVER_ROUNDS is not set")
	}
	scene := newLaneScene(t)
	pool := scene.outbox.deps.Store.Pool
	// The scene's own outbox holds the row: the test starts with nobody holding it.
	if _, err := pool.Exec(t.Context(), `delete from duty_holds where name = $1`, publisherHold); err != nil {
		t.Fatal(err)
	}
	measure := func(lapse bool) time.Duration {
		holder, next := New(scene.outbox.deps), New(scene.outbox.deps)
		options := publisherHoldOptions
		options.Token, options.Clock = holder.token, holder.holdClock
		hold, err := duty.TryHold(t.Context(), pool, publisherHold, holder.instance, options)
		if err != nil || hold == nil {
			t.Fatalf("take the hold: %v %v", hold, err)
		}
		var lapsesAt time.Time
		if lapse {
			// The row passes to a process that does not exist, as a killed holder's: nobody renews it.
			if err := pool.QueryRow(t.Context(), `update duty_holds set holder = $2 where name = $1 returning expires_at`, publisherHold, uuid.New()).Scan(&lapsesAt); err != nil {
				t.Fatal(err)
			}
		}
		waits := standbyWaits(next)
		ctx, stop := context.WithCancel(t.Context())
		var beside sync.WaitGroup
		beside.Go(func() { next.listen(ctx) })
		beside.Go(func() { next.wakeOnConnectionChange(ctx) })
		type take struct {
			hold *duty.Hold
			at   time.Time
		}
		took := make(chan take, 1)
		go func() { taken := next.standby(ctx); took <- take{taken, time.Now()} }()
		testwait.Until(t, "the standby waiting", func() (int64, bool) { now := waits(); return now, now > 0 })
		time.Sleep(50 * time.Millisecond)
		from := lapsesAt
		if !lapse {
			from = time.Now()
			if err := hold.Release(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		taken := testwait.Receive(t, "the standby's take", took)
		if err := taken.hold.Release(t.Context()); err != nil {
			t.Fatal(err)
		}
		_ = hold.Release(context.Background())
		stop()
		beside.Wait()
		return taken.at.Sub(from)
	}
	for _, kind := range []struct {
		name   string
		lapse  bool
		rounds int
	}{{"release", false, rounds}, {"lapse", true, max(rounds/8, 3)}} {
		times := make([]time.Duration, 0, kind.rounds)
		for range kind.rounds {
			times = append(times, measure(kind.lapse))
		}
		slices.Sort(times)
		at := func(q float64) string {
			return fmt.Sprintf("%.1fms", float64(times[int(q*float64(len(times)-1))].Microseconds())/1000)
		}
		fmt.Printf("TAKEOVER %s %s n=%d min=%s p50=%s p90=%s max=%s\n", os.Getenv("TAKEOVER_LABEL"), kind.name, len(times), at(0), at(0.5), at(0.9), at(1))
	}
}
