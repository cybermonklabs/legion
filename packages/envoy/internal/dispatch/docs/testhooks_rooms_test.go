//go:build testhooks

package docs

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func requireRoomCounters(t *testing.T, service *Service, artifactID string) RoomCounters {
	t.Helper()
	counters, err := service.RoomCounters(artifactID)
	if err != nil {
		t.Fatalf("read the room counters: %v", err)
	}
	return counters
}

func awaitHeldRoomPersistence(t *testing.T, service *Service, artifactID string) <-chan struct{} {
	t.Helper()
	waiter := &doneAsked{Context: t.Context(), asked: make(chan struct{})}
	returned := make(chan struct{}, 1)
	go func() {
		service.hooks.awaitPersistenceHold(waiter, artifactID)
		returned <- struct{}{}
	}()
	testwait.UntilBeforeAnswer(t, "the persistence waiter to snapshot its hold", "persistence", returned, func() (bool, bool) {
		select {
		case <-waiter.asked:
			return true, true
		default:
			return false, false
		}
	})
	return returned
}

func TestExplicitReleaseEndsEitherRoomPersistenceHold(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		untilFlush    bool
		beforeWaiting bool
	}{
		{"duration before waiting", false, true},
		{"duration after waiting", false, false},
		{"until flush before waiting", true, true},
		{"until flush after waiting", true, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			service := &Service{hooks: newTestHooks()}
			const artifactID = "held-document"
			hold := service.HoldRoomPersistence
			if row.untilFlush {
				hold = service.HoldRoomPersistenceUntilFlush
			}
			if err := hold(artifactID, time.Hour); err != nil {
				t.Fatal(err)
			}
			if row.beforeWaiting {
				if err := service.ReleaseRoomPersistenceHold(artifactID); err != nil {
					t.Fatal(err)
				}
				testwait.Returns(t, "persistence to pass a hold released before its snapshot", func() {
					service.hooks.awaitPersistenceHold(t.Context(), artifactID)
				})
			} else {
				returned := awaitHeldRoomPersistence(t, service, artifactID)
				if err := service.ReleaseRoomPersistenceHold(artifactID); err != nil {
					t.Fatal(err)
				}
				testwait.Receive(t, "the parked persistence waiter to pass its released hold", returned)
			}
			if err := service.ReleaseRoomPersistenceHold(artifactID); err != nil {
				t.Fatalf("release the hold again: %v", err)
			}
			service.hooks.releaseFlushHold(artifactID)
			service.hooks.mu.Lock()
			released := service.hooks.countersLocked(artifactID).FlushReleasedHolds
			service.hooks.mu.Unlock()
			if released != 0 {
				t.Fatalf("explicit release counted %d flush-released holds, want none", released)
			}
		})
	}
}

func TestLegacyFlushReleasesOnlyUntilFlushRoomPersistenceHolds(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		untilFlush    bool
		beforeWaiting bool
		duration      time.Duration
		want          int64
	}{
		{"duration before waiting", false, true, time.Hour, 0},
		{"duration after waiting", false, false, time.Hour, 0},
		{"until flush before waiting", true, true, time.Hour, 1},
		{"until flush after waiting", true, false, time.Hour, 1},
		{"expired until flush", true, true, -time.Second, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			service := &Service{hooks: newTestHooks()}
			const artifactID = "held-document"
			hold := service.HoldRoomPersistence
			if row.untilFlush {
				hold = service.HoldRoomPersistenceUntilFlush
			}
			if err := hold(artifactID, row.duration); err != nil {
				t.Fatal(err)
			}
			var returned <-chan struct{}
			if !row.beforeWaiting {
				returned = awaitHeldRoomPersistence(t, service, artifactID)
			}
			service.hooks.releaseFlushHold(artifactID)
			if row.untilFlush {
				if row.beforeWaiting {
					testwait.Returns(t, "persistence to pass a hold flushed before its snapshot", func() {
						service.hooks.awaitPersistenceHold(t.Context(), artifactID)
					})
				} else {
					testwait.Receive(t, "legacy flush to release the until-flush hold", returned)
				}
			} else {
				later := awaitHeldRoomPersistence(t, service, artifactID)
				if err := service.ReleaseRoomPersistenceHold(artifactID); err != nil {
					t.Fatal(err)
				}
				if returned != nil {
					testwait.Receive(t, "explicit release to wake the duration hold's first waiter", returned)
				}
				testwait.Receive(t, "explicit release to wake the duration hold's later waiter", later)
			}
			service.hooks.releaseFlushHold(artifactID)
			service.hooks.mu.Lock()
			released := service.hooks.countersLocked(artifactID).FlushReleasedHolds
			service.hooks.mu.Unlock()
			if released != row.want {
				t.Fatalf("legacy flush counted %d released holds, want %d", released, row.want)
			}
		})
	}
}

func TestRoomPersistenceHoldHooksAreOffWithoutTestHooks(t *testing.T) {
	t.Parallel()
	service := &Service{}
	for _, hold := range []func(string, time.Duration) error{service.HoldRoomPersistence, service.HoldRoomPersistenceUntilFlush} {
		if err := hold("document", time.Hour); !errors.Is(err, ErrTestHooksOff) {
			t.Fatalf("hold without test hooks: %v, want ErrTestHooksOff", err)
		}
	}
	if err := service.ReleaseRoomPersistenceHold("document"); !errors.Is(err, ErrTestHooksOff) {
		t.Fatalf("release without test hooks: %v, want ErrTestHooksOff", err)
	}
	testwait.Returns(t, "persistence without test hooks to pass", func() {
		service.hooks.awaitPersistenceHold(context.Background(), "document")
		service.hooks.releaseFlushHold("document")
	})
}
