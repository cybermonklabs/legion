package pgmigrate

import (
	"log/slog"

	"github.com/jackc/pgx/v5/pgconn"
)

const runningMigration = "pgmigrate: the running migration"

// LogWarning is the [pgconn.NoticeHandler] of a pool that a runner migrates on, set before the pool connects: pgx drops
// each notice of a connection that has none. It logs each WARNING that a migration's own statements raise, under the
// migration's file name, and nothing that any other statement of the pool raises.
func LogWarning(conn *pgconn.PgConn, notice *pgconn.Notice) {
	migration, runs := conn.CustomData()[runningMigration].(string)
	if !runs || notice.SeverityUnlocalized != "WARNING" {
		return
	}
	slog.Warn("pgmigrate: a migration raised a warning", "migration", migration, "warning", notice.Message)
}

func markRunning(conn *pgconn.PgConn, migration string) (ended func()) {
	conn.CustomData()[runningMigration] = migration
	return func() { delete(conn.CustomData(), runningMigration) }
}
