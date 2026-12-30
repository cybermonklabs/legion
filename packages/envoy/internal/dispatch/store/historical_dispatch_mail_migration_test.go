package store

import (
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/stretchr/testify/require"
)

func TestHistoricalDispatchMailRollbackRefuses(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openMigratedTestStore(t, 20261230085833)
	var count int
	require.NoError(t, database.Pool.QueryRow(ctx, `select count(*) from historical_dispatch_mail`).Scan(&count))
	require.Zero(t, count)
	for _, name := range []string{
		"20261230081835_historical_dispatch_mail",
		"20261230085333_historical_dispatch_mail_quarantine",
		"20261230085833_historical_dispatch_mail_operator_quarantine",
	} {
		t.Run(name, func(t *testing.T) {
			down, err := migrationFiles.ReadFile("migrations/" + name + ".down.sql")
			require.NoError(t, err)
			tx, err := database.Pool.Begin(ctx)
			require.NoError(t, err)
			defer tx.Rollback(ctx)
			_, err = tx.Exec(ctx, string(down))
			require.True(t, ReadSQLState(err).Is(pgerrcode.ObjectNotInPrerequisiteState),
				"PostgreSQL cannot prove that the broker copy is settled or that release cannot repeat: %v", err)
		})
	}
}
