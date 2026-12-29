package store

import (
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/stretchr/testify/require"
)

func TestArchitectReturnRollbackRefusesWithoutBrokerEvidence(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openMigratedTestStore(t, 20261229160927)
	down, err := migrationFiles.ReadFile("migrations/20261229160927_outbox_architect_returns.down.sql")
	require.NoError(t, err)
	var returns int
	require.NoError(t, database.Pool.QueryRow(ctx, `select count(*) from outbox_architect_returns`).Scan(&returns))
	require.Zero(t, returns)

	tx, err := database.Pool.Begin(ctx)
	require.NoError(t, err)
	defer tx.Rollback(ctx)
	_, err = tx.Exec(ctx, string(down))
	require.True(t, ReadSQLState(err).Is(pgerrcode.ObjectNotInPrerequisiteState),
		"an empty return table gives no evidence about copies held only by JetStream: %v", err)
}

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
	require.True(t, ReadSQLState(rollback()).Is(pgerrcode.ObjectNotInPrerequisiteState),
		"a settled event gives no evidence about copies held only by JetStream")
	require.True(t, tableExists(t, database, table))
	var returns int
	require.NoError(t, database.Pool.QueryRow(ctx, `select count(*) from outbox_architect_returns where event_id = $1`, eventID).Scan(&returns))
	require.Equal(t, 1, returns)
}
