package roles

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// A bucket's open holds no lock of Buckets across a reconnect's handshake. While the hub holds its
// answer to the client's CONNECT, nats.go holds its connection lock, and the open's STREAM.INFO
// waits for it. The open was made under b.mu with no context, so it held b.mu until the handshake
// attempt ended, long after the read that made it had answered its caller: every other read of
// Buckets waited behind it. The row decides by events, never by how long a call took: a read made
// during the hold begins its open with b.mu free, which the row reads as the open begins
// (openBucketHook); a second caller takes b.mu while that open has begun and not ended, since the
// open waits for it; and the read answers its caller, at its own bound, within the attempt held when
// it began (HandshakeHold.AnswersWithinAttempt).
//
// The read's bound is production's readTimeout on the Buckets' fake clock, which the row moves to
// that bound once it is armed and the second caller has had its turn at b.mu. The held attempt ends
// only when the row ends it (HoldReconnectUntilEnded), so no timer of the client's ends it under
// the row; the client's own connect timeout, read before the hold replaces it, is what the bound
// must lie within, so a read answers its caller before the attempt that holds it could end, and the
// row reads the two values rather than racing them. The client redials at once after the hold's cut
// (WithPromptReconnect), a library's timer the row does not assert.
//
// The role bucket does not exist, so no read keeps a handle and the read in the hold opens one, as
// a first read after a reconnect does. The controls: a read before the hold and one after its
// release answer the role's empty claim, so the row's answers are the hold's. The negative controls:
// bucket as it was (OpenKeyValue with context.Background() under b.mu), and an open under b.mu with
// any bound, 150 ms or the read's own, begin the open with b.mu held; and a readTimeout past the
// client's connect timeout fails the read of the armed bound.
func TestABucketsOpenHoldsNoLockAcrossAHeldHandshake(t *testing.T) {
	_, url := testnats.Start(t)
	hold := testnats.StartHandshakeHold(t, url)
	client, err := bus.Connect([]string{hold.URL()}, bus.WithPromptReconnect())
	if err != nil {
		t.Fatalf("connect through the handshake hold: %v", err)
	}
	t.Cleanup(client.Close)
	t.Cleanup(hold.Release)
	start := time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)
	fake := clocktest.New(start)
	buckets := NewBuckets(client, Windows{})
	buckets.clock = fake
	if claim, err := buckets.RoleClaim(t.Context(), "reviewer"); err != nil || claim.HolderSessionID != "" {
		t.Fatalf("control: before the hold the claim with no role bucket is %+v, %v; want none", claim, err)
	}

	conn := client.Connection()
	// The client's own connect timeout, before the hold gives it the test's own.
	connectTimeout := conn.Opts.Timeout
	hold.HoldReconnectUntilEnded(t, conn)
	// At each open's start: whether b.mu was free, so the row reads that the open runs with it
	// released. The open then waits until the second caller has had its turn at b.mu, so that
	// caller tries while the open has begun and not ended.
	opens := make(chan bool, 16)
	secondDone := make(chan struct{})
	seeOpen := func() {
		free := buckets.mu.TryLock()
		if free {
			buckets.mu.Unlock()
		}
		opens <- free
		_, _ = testwait.ReceiveInHelper("openBucketHook", "the second caller's turn at b.mu", secondDone)
	}
	openBucketHook.Store(&seeOpen)
	t.Cleanup(func() { openBucketHook.Store(nil) })
	bound := start.Add(readTimeout)
	var armed []time.Time
	read := make(chan error, 1)
	answers := hold.AnswersWithinAttempt(t, conn, "a read of the role's claim, a second caller of b.mu, and the move of the read's clock to its bound,",
		func() error {
			_, err := buckets.RoleClaim(t.Context(), "reviewer")
			read <- err
			return err
		},
		func() error {
			defer close(secondDone)
			select {
			case free := <-opens:
				if !free {
					return errOpenUnderLock
				}
			case err := <-read:
				read <- err
				return errNoOpen
			}
			// The open has begun with b.mu free and waits for this caller: it takes b.mu now.
			buckets.mu.Lock()
			buckets.mu.Unlock()
			return nil
		},
		// Once the second caller has had its turn, the read's bound is moved to: the read answers
		// there, with the open still waiting on nats.go's lock.
		func() error {
			if _, err := testwait.ReceiveInHelper("the move to the read's bound", "the second caller's turn at b.mu", secondDone); err != nil {
				return err
			}
			if err := testwait.InHelper("the move to the read's bound", fmt.Sprintf("the read's bound armed on the Buckets' clock at %s", bound.Format(time.RFC3339Nano)), func() bool {
				armed = fake.Armed()
				return slices.Contains(armed, bound)
			}); err != nil {
				return err
			}
			fake.Set(bound)
			return nil
		})
	if answers[2] != nil {
		t.Fatalf("the move to the read's bound: %v", answers[2])
	}
	if answers[1] != nil {
		t.Fatalf("a second caller of b.mu: %v", answers[1])
	}
	if !errors.Is(answers[0], context.DeadlineExceeded) {
		t.Fatalf("a read of the role's claim answered %v while the handshake was held, want its bound's context.DeadlineExceeded", answers[0])
	}
	// The bound the read armed lies within the client's own connect timeout, both read from where
	// they are set: a read answers its caller before nats.go would end the attempt that holds it.
	if limit := start.Add(connectTimeout); len(armed) == 0 || !armed[0].Before(limit) {
		t.Fatalf("the read's bound is armed at %v, want it before %s, the client's connect timeout (%s) on: a read would wait out the attempt that holds it", armed, limit.Format(time.RFC3339Nano), connectTimeout)
	}

	openBucketHook.Store(nil)
	hold.Release()
	// The Buckets' fake is never moved again, so each read's one bound here is the shared wait's
	// (testwait.Context), and a read nats.go refuses while it reconnects is read again.
	ctx := testwait.Context(t)
	testwait.Until(t, "the role's empty claim, once the hold was released", func() (string, bool) {
		claim, err := buckets.RoleClaim(ctx, "reviewer")
		return fmt.Sprintf("%+v, %v", claim, err), err == nil && claim.HolderSessionID == ""
	})
}

var (
	errOpenUnderLock = errors.New("the read began its bucket's open with b.mu held, so every other read of Buckets waits behind the open")
	errNoOpen        = errors.New("control: the read answered without opening its bucket")
)
