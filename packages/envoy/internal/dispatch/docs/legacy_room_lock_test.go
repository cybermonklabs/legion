package docs

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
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

func TestRoomLockInspectionUsesTheSignedPreviousReleaseKey(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"default", "shadowed"} {
		t.Run(path, func(t *testing.T) {
			database := lockHashStore(t, storetest.Open(t), path == "shadowed")
			ctx := testwait.Context(t)
			var room string
			if err := database.Pool.QueryRow(ctx, `select 'signed-room-' || n from generate_series(1, 1000) n
				where hashtext('signed-room-' || n) < 0 limit 1`).Scan(&room); err != nil {
				t.Fatal(err)
			}
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.Background())
			if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtext($1))`, room); err != nil {
				t.Fatal(err)
			}
			if read, err := readRoomQueryMembers(ctx, tx, room, true); err != nil || !read.locked {
				t.Fatalf("the negative previous-release key is held: %t, %v", read.locked, err)
			}
			if read, err := readRoomQueryMembers(ctx, tx, room, false); err != nil || read.locked {
				t.Fatalf("lock inspection disabled: locked %t, %v", read.locked, err)
			}
			if err := tx.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if read, err := readRoomQueryMembers(ctx, database.Pool, room, true); err != nil || read.locked {
				t.Fatalf("the negative previous-release key after release: held %t, %v", read.locked, err)
			}
		})
	}
}
