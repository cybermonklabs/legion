package startup

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// If this test fails because it is brittle, delete it.
func TestABuildIsNotAnnouncedOnceAnotherServesDuringTheWait(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	registerStopped(t, database, c1)
	keys, err := auth.ParseSigningKeys("startup-test-key")
	if err != nil {
		t.Fatal(err)
	}
	busy := func(ctx context.Context, tx pgx.Tx) error {
		return store.LockOwner(ctx, tx, store.ProjectOwner("CORE"))
	}
	deps := serving(database.Pool, &recordingPublisher{}, c1)
	deps.Agreed = func(ctx context.Context, tx pgx.Tx) (func(), error) { return nil, busy(ctx, tx) }
	announcer := New(deps)
	err = storetest.AnswerAfterWait(t, database, busy, func() error {
		for {
			if _, err := announcer.announce(t.Context()); !errors.Is(err, context.DeadlineExceeded) {
				return err
			}
		}
	}, func(other *store.Store) error {
		registration, err := processes.Register(t.Context(), other.Pool,
			processes.Instance{Commit: c2, SigningKeys: keys.Fingerprints(), Clock: clocktest.New(time.Now())}, nil)
		if err == nil {
			t.Cleanup(func() { _ = registration.Deregister(context.Background()) })
		}
		return err
	})
	if rows := announcements(t, database); err != nil || len(rows) != 0 {
		t.Errorf("the announcement that waited: %v, and %+v is announced; want none while a process serves %s", err, rows, c2)
	}
}
