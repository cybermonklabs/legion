package pgmigrate

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// PinConcurrentIndexSession prepares an idle, dedicated connection for a concurrent index build
// or rebuild. The caller must close the connection when finished; these are session settings.
func (l Locking) PinConcurrentIndexSession(ctx context.Context, conn *pgx.Conn) error {
	if conn.PgConn().TxStatus() != 'I' {
		return errors.New("concurrent index session must be idle")
	}
	if err := l.PinSession(ctx, conn); err != nil {
		return err
	}
	bound, args := setConfig(false, []setting{{"lock_timeout", l.indexBuildTimeoutSetting()}})
	if _, err := conn.Exec(ctx, bound, args...); err != nil {
		return fmt.Errorf("set concurrent index lock_timeout: %w", err)
	}
	if _, err := conn.Exec(ctx, indexBuildSettings, IndexBuildMaintenanceWorkMem); err != nil {
		return fmt.Errorf("set concurrent index build settings: %w", err)
	}
	return nil
}

// ExecConcurrentReindexOutlivingCancel runs one named concurrent reindex on a dedicated
// idle connection. Once sent is called, cancellation does not cancel the server statement.
func (l Locking) ExecConcurrentReindexOutlivingCancel(ctx context.Context, conn *pgx.Conn, index pgx.Identifier, sent func()) error {
	if err := l.PinConcurrentIndexSession(ctx, conn); err != nil {
		return err
	}
	if len(index) != 2 || index[0] == "" || index[1] == "" {
		return errors.New("concurrent reindex needs a schema-qualified index")
	}
	migration := Migration{Name: "reindex " + index.Sanitize(), SQL: "reindex index concurrently " + index.Sanitize(), NonTransactional: true}
	return l.execWatched(ctx, conn, migration, nil, sent)
}
