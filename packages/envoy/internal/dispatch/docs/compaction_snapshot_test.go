package docs

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestCompactionForgetsOnlyAfterItsRoomLockWithoutRequestCommitSteps(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	room := storeAgedRows(t, database, 2, time.Hour)
	if _, err := database.Pool.Exec(t.Context(), "delete from doc_updates where artifact_id = $1", room); err != nil {
		t.Fatal(err)
	}
	steps := 0
	ctx := store.WithBeforeRequestWriteCommit(store.WithBeforeCommit(t.Context(), func(context.Context, pgx.Tx) error {
		steps++
		return errors.New("the request's room step")
	}), func(context.Context, pgx.Tx) error {
		steps++
		return errors.New("the request's key mark")
	})
	holder, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.Background())
	if err := lockDocumentRoom(t.Context(), holder, room); err != nil {
		t.Fatal(err)
	}
	if _, err := holder.Exec(t.Context(), "lock table doc_compaction_owed in access share mode"); err != nil {
		t.Fatal(err)
	}
	impatient := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
	})
	pool, err := impatient.Pool.Compaction()
	if err != nil {
		t.Fatal(err)
	}
	var backend uint32
	if err := pool.QueryRow(t.Context(), "select pg_backend_pid()").Scan(&backend); err != nil {
		t.Fatal(err)
	}
	type result struct {
		forgotten bool
		err       error
	}
	answered := make(chan result, 1)
	go func() {
		forgotten, err := forgetCompactionCandidate(ctx, pool, room)
		answered <- result{forgotten, err}
	}()
	testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
	if answer, early := storetest.WaitForQueuedBehind(t, holder, backend, answered); early {
		t.Fatalf("cleanup answered before the room lock: %+v", answer)
	}
	var relationLocked bool
	if err := database.Pool.QueryRow(t.Context(), "select exists (select 1 from pg_locks where pid = $1 and relation = 'doc_compaction_owed'::regclass and mode = 'RowExclusiveLock' and granted)", backend).Scan(&relationLocked); err != nil {
		t.Fatal(err)
	}
	if relationLocked {
		t.Error("cleanup touched its owed row before taking the room lock")
	}
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	answer := testwait.Receive(t, "the compaction entry to be forgotten after its room lock", answered)
	if answer.err != nil || !answer.forgotten || steps != 0 {
		t.Fatalf("forgotten=%t, %v, request steps=%d; want true, nil and 0", answer.forgotten, answer.err, steps)
	}
}
