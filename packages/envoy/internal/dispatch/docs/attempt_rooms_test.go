package docs

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestARoomThatAWriteFailedHoldsTheNextAttemptUntilItIsBack(t *testing.T) {
	t.Parallel()
	for _, place := range []struct {
		name  string
		under func(context.Context) context.Context
		holds bool
	}{
		{"by the attempt itself", func(ctx context.Context) context.Context { return ctx }, true},
		{"beside the attempt", store.AsideFromRequest, true},
		{"by work that outlives the attempt", store.WithoutAttempt, false},
	} {
		t.Run(place.name, func(t *testing.T) {
			t.Parallel()
			service, room := newTestService(t)
			evicting, release := make(chan struct{}), make(chan struct{})
			letGo := sync.OnceFunc(func() { close(release) })
			defer letGo()
			service.beforeFailedEviction = func(string) {
				close(evicting)
				<-release
			}
			waiting := testwait.Context(t)
			attemptCtx, attempt := store.WithAttempt(waiting)
			ctx := place.under(attemptCtx)
			tx, err := service.store.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			_, ledger := service.Join(ctx, tx)
			defer ledger.Discard()
			ledger.flushes = []*RoomFlush{
				{room: room, versions: []persistence.Version{1}},
				{room: room, versions: []persistence.Version{2}},
			}
			ledger.fail(errors.New("the test's commit was refused"))
			testwait.Receive(t, "the failed room's eviction to begin", evicting)

			rooms := attempt.Rooms()
			if !place.holds {
				if len(rooms) != 0 {
					t.Fatalf("the next attempt waits for %+v, want no wait", rooms)
				}
				return
			}
			if len(rooms) != 1 || rooms[0].ArtifactID != room || rooms[0].FailedAt.IsZero() || rooms[0].RecoveredAt != nil {
				t.Fatalf("the next attempt waits for %+v, want the one failed room %s", rooms, room)
			}
			short, cancel := context.WithTimeout(waiting, 20*time.Millisecond)
			defer cancel()
			if err := attempt.RoomsRecovered(short); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("the wait for a room that is not back yet ended with %v, want its deadline", err)
			}
			letGo()
			if err := attempt.RoomsRecovered(waiting); err != nil {
				t.Fatalf("the wait for the room once it was let go: %v", err)
			}
			if back := attempt.Rooms()[0]; back.RecoveredAt == nil || back.RecoveredAt.Before(back.FailedAt) {
				t.Fatalf("the room failed at %v and came back at %v", back.FailedAt, back.RecoveredAt)
			}
		})
	}
}
