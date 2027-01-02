package store

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func graphRelationshipViewerOpen(t *testing.T, database *Store, projects string, open bool) pgx.Tx {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	openSetting := "false"
	if open {
		openSetting = "true"
	}
	graphRelationshipExec(t, tx, `set local role dispatch_app`)
	graphRelationshipExec(t, tx, `select set_config('dispatch.viewer_sees', $1, true), set_config('dispatch.viewer_open', $2, true),
		set_config('dispatch.viewer_person', 'alice', true), set_config('dispatch.viewer_session', '', true),
		set_config('dispatch.viewer_project', '', true)`, projects, openSetting)
	return tx
}

func graphRelationshipExec(t *testing.T, q interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, statement string, args ...any) {
	t.Helper()
	if _, err := q.Exec(context.Background(), statement, args...); err != nil {
		t.Fatal(err)
	}
}
