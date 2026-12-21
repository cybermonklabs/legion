package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/testwait"
)

// One session at a time holds a two-key session advisory lock taken through WithSessionKeyPair: a
// second holder's poll waits and then gets the key once the first frees it; a single try of a held
// key answers ErrSessionKeyPairHeld at once, with its function never run; and a poll that fails,
// its context ended while the key is held, closes its connection out of the pool.
func TestASessionKeyPairIsHeldByOneSessionAtATime(t *testing.T) {
	t.Parallel()
	database := openTestStoreWithPool(t, func(config *pgxpool.Config) { config.MaxConns = 3 })
	ctx := context.Background()
	const key = "41"

	holding, release := make(chan struct{}), make(chan struct{})
	first := make(chan error, 1)
	go func() {
		first <- database.WithSessionKeyPair(ctx, FollowRemovalLockNamespace, key, 0, func(context.Context, *pgxpool.Conn) error {
			close(holding)
			<-release
			return nil
		})
	}()
	testwait.Receive(t, "the first holder to take the key", holding)

	ran := false
	err := database.WithSessionKeyPair(ctx, FollowRemovalLockNamespace, key, 0, func(context.Context, *pgxpool.Conn) error {
		ran = true
		return nil
	})
	if !errors.Is(err, ErrSessionKeyPairHeld) || ran {
		t.Fatalf("one try of the held key: %v, ran %t; want ErrSessionKeyPairHeld and nothing run", err, ran)
	}

	before := database.Pool.Stat().TotalConns()
	cancelled, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	err = database.WithSessionKeyPair(cancelled, FollowRemovalLockNamespace, key, time.Minute, func(context.Context, *pgxpool.Conn) error {
		ran = true
		return nil
	})
	if err == nil || errors.Is(err, ErrSessionKeyPairHeld) || ran {
		t.Fatalf("a poll whose context ended: %v, ran %t; want the context's error and nothing run", err, ran)
	}
	testwait.Until(t, "the failed poll's connection to leave the pool", func() (int32, bool) {
		total := database.Pool.Stat().TotalConns()
		return total, total < before
	})

	second := make(chan error, 1)
	took := make(chan struct{})
	go func() {
		second <- database.WithSessionKeyPair(ctx, FollowRemovalLockNamespace, key, time.Minute, func(context.Context, *pgxpool.Conn) error {
			close(took)
			return nil
		})
	}()
	select {
	case <-took:
		t.Fatal("the second holder took the key while the first held it")
	case <-time.After(300 * time.Millisecond):
	}
	close(release)
	if err := testwait.Receive(t, "the first holder to free the key", first); err != nil {
		t.Fatalf("the first holder: %v", err)
	}
	testwait.Receive(t, "the second holder to take the key once the first freed it", took)
	if err := testwait.Receive(t, "the second holder's return", second); err != nil {
		t.Fatalf("the second holder: %v", err)
	}
}
