package store

import (
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/stretchr/testify/require"
)

func TestArchitectReturnRollbackWaitsForTheReopenedEvent(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const version = 20261229160927
	const table = "outbox_architect_returns"
	database := openMigratedTestStore(t, version)
	down, err := migrationFiles.ReadFile("migrations/20261229160927_outbox_architect_returns.down.sql")
	require.NoError(t, err)
	var eventID int64
	require.NoError(t, database.Pool.QueryRow(ctx, `
		insert into events (type, actor, payload, notify, seq)
		values ('comment.created', '{"kind":"user","id":"alice"}', '{}', true, 0)
		returning id
	`).Scan(&eventID))
	_, err = database.Pool.Exec(ctx, `
		insert into outbox_architect_returns (stream_id, stream_sequence, event_id, subject, handover)
		values ('stream', 6, $1, 'notifications.agent.old_architect', true)
	`, eventID)
	require.NoError(t, err)

	rollback := func() error {
		t.Helper()
		tx, err := database.Pool.Begin(ctx)
		require.NoError(t, err)
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, string(down)); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
	require.True(t, ReadSQLState(rollback()).Is(pgerrcode.ObjectNotInPrerequisiteState), "an unprocessed return must survive rollback")
	_, err = database.Pool.Exec(ctx, `update outbox_architect_returns set processed_at = now() where event_id = $1`, eventID)
	require.NoError(t, err)
	require.True(t, ReadSQLState(rollback()).Is(pgerrcode.ObjectNotInPrerequisiteState), "a reopened but unpublished event must keep its routing records")
	require.True(t, tableExists(t, database, table))

	_, err = database.Pool.Exec(ctx, `update events set published_at = now() where id = $1`, eventID)
	require.NoError(t, err)
	require.NoError(t, rollback())
	require.False(t, tableExists(t, database, table))
	require.NoError(t, database.migrate(ctx, migrationsThrough(t, version)))
	require.True(t, tableExists(t, database, table))
}
