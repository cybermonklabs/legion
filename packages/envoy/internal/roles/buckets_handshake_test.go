//go:build testhooks

package roles

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
func TestABucketsReadMadeDuringAHeldHandshakeSendsNothingAndItsOpenHoldsNoLock(t *testing.T) {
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
	connectTimeout := conn.Opts.Timeout
	hold.HoldReconnectUntilEnded(t, conn)
	opened := make(chan struct{}, 16)
	recordOpen := func() { opened <- struct{}{} }
	openBucketHook.Store(&recordOpen)
	t.Cleanup(func() { openBucketHook.Store(nil) })
	bound := start.Add(readTimeout)
	var armed []time.Time
	answers := hold.AnswersWithinAttempt(t, conn, "a read of the role's claim during the held handshake, and a second caller of b.mu with the move of the read's clock to its bound,",
		func() error {
			_, err := buckets.RoleClaim(t.Context(), "reviewer")
			return err
		},
		func() error {
			if err := testwait.InHelper("the move to the read's bound", fmt.Sprintf("the read's bound armed on the Buckets' clock at %s", bound.Format(time.RFC3339Nano)), func() bool {
				armed = fake.Armed()
				return slices.Contains(armed, bound)
			}); err != nil {
				return err
			}
			if !buckets.mu.TryLock() {
				fake.Set(bound)
				return errReadUnderLock
			}
			buckets.mu.Unlock()
			fake.Set(bound)
			return nil
		})
	if answers[1] != nil {
		t.Fatalf("a second caller of b.mu and the move to the read's bound: %v", answers[1])
	}
	if !errors.Is(answers[0], bus.ErrReconnecting) || !errors.Is(answers[0], context.DeadlineExceeded) {
		t.Fatalf("a read of the role's claim answered %v while the handshake was held, want ErrReconnecting with its bound's context.DeadlineExceeded", answers[0])
	}
	select {
	case <-opened:
		t.Fatal("a read of the role's claim began its bucket's open during the held handshake")
	default:
	}
	if limit := start.Add(connectTimeout); len(armed) == 0 || !armed[0].Before(limit) {
		t.Fatalf("the read's bound is armed at %v, want it before %s, the client's connect timeout (%s) on: a read would wait out the attempt that holds it", armed, limit.Format(time.RFC3339Nano), connectTimeout)
	}

	openBucketHook.Store(nil)
	hold.Release()
	ctx := testwait.Context(t)
	testwait.Until(t, "the role's empty claim, once the hold was released", func() (string, bool) {
		claim, err := buckets.RoleClaim(ctx, "reviewer")
		return fmt.Sprintf("%+v, %v", claim, err), err == nil && claim.HolderSessionID == ""
	})

	conn = client.Connection()
	type openBegun struct {
		free    bool
		release func()
		err     error
	}
	begun := make(chan openBegun, 1)
	secondDone := make(chan struct{})
	var once sync.Once
	holdTheLock := func() {
		once.Do(func() {
			free := buckets.mu.TryLock()
			if free {
				buckets.mu.Unlock()
			}
			release, err := hold.TakeWriteLock(conn)
			begun <- openBegun{free: free, release: release, err: err}
			_, _ = testwait.ReceiveInHelper("openBucketHook", "the second caller's turn at b.mu", secondDone)
		})
	}
	openBucketHook.Store(&holdTheLock)
	var release func()
	t.Cleanup(func() {
		if release != nil {
			release()
		}
	})
	connectedBound := fake.Now().Add(readTimeout)
	read := make(chan error, 1)
	answers = testnats.Answers(t, "a read of the role's claim whose open waits for nats.go's lock, a second caller of b.mu, and the move of the read's clock to its bound,",
		func() error {
			_, err := buckets.RoleClaim(t.Context(), "reviewer")
			read <- err
			return err
		},
		func() error {
			defer close(secondDone)
			select {
			case got := <-begun:
				release = got.release
				if got.err != nil {
					return got.err
				}
				if !got.free {
					return errOpenUnderLock
				}
			case err := <-read:
				read <- err
				return errNoOpen
			}
			buckets.mu.Lock()
			buckets.mu.Unlock()
			return nil
		},
		func() error {
			if _, err := testwait.ReceiveInHelper("the move to the read's bound", "the second caller's turn at b.mu", secondDone); err != nil {
				return err
			}
			if err := testwait.InHelper("the move to the read's bound", fmt.Sprintf("the read's bound armed on the Buckets' clock at %s", connectedBound.Format(time.RFC3339Nano)), func() bool {
				return slices.Contains(fake.Armed(), connectedBound)
			}); err != nil {
				return err
			}
			fake.Set(connectedBound)
			return nil
		})
	if answers[1] != nil {
		t.Fatalf("a second caller of b.mu: %v", answers[1])
	}
	if answers[2] != nil {
		t.Fatalf("the move to the read's bound: %v", answers[2])
	}
	if !errors.Is(answers[0], context.DeadlineExceeded) {
		t.Fatalf("a read of the role's claim whose open waited for nats.go's lock answered %v, want its bound's context.DeadlineExceeded", answers[0])
	}
	testnats.RequireLockHeld(t, conn)
	openBucketHook.Store(nil)
	release()
	testwait.Until(t, "the role's empty claim, once the lock was let go", func() (string, bool) {
		claim, err := buckets.RoleClaim(ctx, "reviewer")
		return fmt.Sprintf("%+v, %v", claim, err), err == nil && claim.HolderSessionID == ""
	})
}

var (
	errOpenUnderLock = errors.New("the read began its bucket's open with b.mu held, so every other read of Buckets waits behind the open")
	errNoOpen        = errors.New("control: the read answered without opening its bucket")
	errReadUnderLock = errors.New("the read held b.mu once its bound was armed, so every other read of Buckets waits behind it")
)
