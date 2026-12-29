package store

import (
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheRunnerGrantReadRefusesAMissingRunnerTable(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	var unread string
	err := database.Pool.QueryRow(testwait.Context(t), readRoleRunnerColumnsUnread, pgx.QueryExecModeExec, readRole, []string{"version"}, "public.the_runner_table_that_does_not_exist").Scan(&unread)
	if !ReadSQLState(err).Is(pgerrcode.UndefinedTable) {
		t.Fatalf("missing runner table read = %q, %v; want SQLSTATE 42P01", unread, err)
	}
}
