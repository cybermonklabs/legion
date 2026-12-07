package roles

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A read of Buckets made while nats.go holds a reconnect's handshake sends nothing and answers at
// its own bound, and a bucket's open that waits for nats.go's connection lock holds no lock of
// Buckets. A read waits for its client's connection within its bound before it starts
// (bus.BoundedOnConnection), so a read made while the hub holds its answer to the client's CONNECT,
// with nats.go holding its connection lock through that handshake, begins no bucket's open. A read
// made while the client is connected begins its open, whose STREAM.INFO waits for nats.go's lock
// whenever something else holds it. The open was made under b.mu with no context, so it held b.mu
// as long as nats.go held its lock, long after the read that made it had answered its caller: every
// other read of Buckets waited behind it. The row decides by events, never by how long a call took.
//
// During a held handshake: the read answers its caller at its own bound, with ErrReconnecting and
// its bound's context.DeadlineExceeded, within the attempt held when it began
// (HandshakeHold.AnswersWithinAttempt); it begins no open (openBucketHook); and a second caller
// takes b.mu while it waits. The read's bound is production's readTimeout on the Buckets' fake
// clock, which the row moves to that bound once it is armed and the second caller has had its turn
// at b.mu. The held attempt ends only when the row ends it (HoldReconnectUntilEnded), so no timer of
// the client's ends it under the row; the client's own connect timeout, read before the hold
// replaces it, is what the bound must lie within, so a read answers its caller before the attempt
// that holds it could end, and the row reads the two values rather than racing them. The client
// redials at once after the hold's cut (WithPromptReconnect), a library's timer the row does not
// assert.
//
// Once the client is connected again: a read begins its open with b.mu free, which the row reads as
// the open begins (openBucketHook), and then holds nats.go's connection lock itself
// (HandshakeHold.TakeWriteLock), as a reconnect's handshake or a write that does not drain holds
// it, so the open's STREAM.INFO waits for that lock; a second caller takes b.mu while the open has
// begun and waits; and the read answers its caller at its own bound while the lock is still held.
//
// Before a read waited for its connection, the row held the handshake under a read that began its
// open at once and read all three of the second part's facts during the hold. A read made during
// the hold sends nothing now (the state table's row "a request made while the connection is down",
// internal/bus), so the open that waits for nats.go's lock is one made while the client is
// connected, and the row reads the same three facts of it there.
//
// The role bucket does not exist, so no read keeps a handle and each read that starts opens one, as
// a first read after a reconnect does. The controls: a read before the hold and one after its
// release answer the role's empty claim, so the row's answers are the hold's and the lock's. The
// negative controls: bucket as it was (OpenKeyValue with context.Background() under b.mu), and an
// open under b.mu with any bound, 150 ms or the read's own, begin the open with b.mu held; a
// readTimeout past the client's connect timeout fails the read of the armed bound; and a
// BoundedOnConnection that starts its call at once begins the open during the hold.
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
	// The client's own connect timeout, before the hold gives it the test's own.
	connectTimeout := conn.Opts.Timeout
	hold.HoldReconnectUntilEnded(t, conn)
	opened := make(chan struct{}, 16)
	noOpen := func() { opened <- struct{}{} }
	openBucketHook.Store(&noOpen)
	t.Cleanup(func() { openBucketHook.Store(nil) })
	bound := start.Add(readTimeout)
	var armed []time.Time
	answers := hold.AnswersWithinAttempt(t, conn, "a read of the role's claim during the held handshake, and a second caller of b.mu with the move of the read's clock to its bound,",
		func() error {
			_, err := buckets.RoleClaim(t.Context(), "reviewer")
			return err
		},
		// While the read waits for its connection, a second caller takes b.mu; then the read's
		// bound is moved to, and the read answers there.
		func() error {
			if err := testwait.InHelper("the move to the read's bound", fmt.Sprintf("the read's bound armed on the Buckets' clock at %s", bound.Format(time.RFC3339Nano)), func() bool {
				armed = fake.Armed()
				return slices.Contains(armed, bound)
			}); err != nil {
				return err
			}
			if !buckets.mu.TryLock() {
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
		t.Fatal("the read made during the held handshake began its bucket's open: it sent a request while the connection was down")
	default:
	}
	// The bound the read armed lies within the client's own connect timeout, both read from where
	// they are set: a read answers its caller before nats.go would end the attempt that holds it.
	if limit := start.Add(connectTimeout); len(armed) == 0 || !armed[0].Before(limit) {
		t.Fatalf("the read's bound is armed at %v, want it before %s, the client's connect timeout (%s) on: a read would wait out the attempt that holds it", armed, limit.Format(time.RFC3339Nano), connectTimeout)
	}

	openBucketHook.Store(nil)
	hold.Release()
	// The Buckets' fake is not moved until the second part, so each read's one bound here is the
	// shared wait's (testwait.Context), and a read nats.go refuses while it reconnects is read again.
	ctx := testwait.Context(t)
	testwait.Until(t, "the role's empty claim, once the hold was released", func() (string, bool) {
		claim, err := buckets.RoleClaim(ctx, "reviewer")
		return fmt.Sprintf("%+v, %v", claim, err), err == nil && claim.HolderSessionID == ""
	})

	// The open of a read made while the client is connected holds nats.go's lock from its start: it
	// reads whether b.mu is free, takes the lock, and waits until the second caller has had its turn
	// at b.mu, so that caller tries while the open has begun and its STREAM.INFO waits for the lock.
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
			// The open has begun with b.mu free and waits, behind nats.go's lock, for this caller: it
			// takes b.mu now.
			buckets.mu.Lock()
			buckets.mu.Unlock()
			return nil
		},
		// Once the second caller has had its turn, the read's bound is moved to: the read answers
		// there, with the open still waiting for nats.go's lock.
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
	if answers[2] != nil {
		t.Fatalf("the move to the read's bound: %v", answers[2])
	}
	if answers[1] != nil {
		t.Fatalf("a second caller of b.mu: %v", answers[1])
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
	errReadUnderLock = errors.New("the read held b.mu while it waited for its connection, so every other read of Buckets waits behind it")
)
