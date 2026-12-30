package docs

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestRoomLocksExcludeThePreviousRelease(t *testing.T) {
	t.Parallel()
	const room = "mixed-release-room"
	previous := func(name string, current func(context.Context, pgx.Tx) error) storetest.LegacyLock {
		return storetest.LegacyLock{
			Name:       name,
			Provenance: "854c264ee3aa8477c7c4077acd9e76796c06094d:packages/envoy/internal/dispatch/docs/persistence.go:lockDocumentRoom",
			Previous:   `select pg_advisory_xact_lock(hashtext($1))`,
			Args:       []any{room},
			Current:    current,
			Bindings:   storetest.LegacyHashtext | storetest.LegacyAdvisory,
		}
	}
	storetest.RequireLegacyLockBindings(t, []storetest.LegacyLock{
		previous("a request's document room (lockDocumentRoom)", func(ctx context.Context, tx pgx.Tx) error {
			return lockDocumentRoom(ctx, tx, room)
		}),
		previous("a room writer's opening (queueRoomLock)", func(ctx context.Context, tx pgx.Tx) error {
			opening := &store.LockBatch{}
			queueRoomLock(opening, room)
			return store.SendBatch(ctx, tx, opening)
		}),
	})
}
