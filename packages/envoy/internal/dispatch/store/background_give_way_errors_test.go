//go:build testhooks

package store

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestOnlyAnEarlyStatementCancellationIsABackgroundGiveWay(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		err     error
		gaveWay bool
	}{
		{"build cancelled by another session", endedIndexBuild(t, ""), true},
		{"build ended by its statement bound", endedIndexBuild(t, "100ms"), false},
		{"unproven cancellation", &pgconn.PgError{Code: pgerrcode.QueryCanceled, Message: "canceling statement due to user request"}, false},
		{"unproven localized timeout", &pgconn.PgError{Code: pgerrcode.QueryCanceled, Message: "annulation de la requête à cause du délai maximal"}, false},
		{"unproven localized cancellation", &pgconn.PgError{Code: pgerrcode.QueryCanceled, Message: "cancelando consulta devido a pedido do usuário"}, false},
		{"unproven statement bound", &pgconn.PgError{Code: pgerrcode.QueryCanceled, Message: "canceling statement due to statement timeout"}, false},
		{"lock timeout", &pgconn.PgError{Code: pgerrcode.LockNotAvailable}, false},
		{"connection failure", errors.New("the test's broken connection"), false},
		{"successful statement", nil, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			got := backgroundGiveWay(row.err)
			if errors.Is(got, ErrIndexBuildGaveWay) != row.gaveWay {
				t.Fatalf("give-way = %v, want marked %t", got, row.gaveWay)
			}
			if row.err != nil && !errors.Is(got, row.err) {
				t.Fatalf("the outcome lost its statement error: %v", got)
			}
		})
	}
	marked := gaveWayError{&pgconn.PgError{Code: pgerrcode.QueryCanceled}}
	if got := backgroundGiveWay(marked); got != marked {
		t.Fatalf("an already classified give-way was wrapped again: %v", got)
	}
}

func endedIndexBuild(t *testing.T, bound string) error {
	t.Helper()
	ctx := testwait.Context(t)
	database := openTestStore(t)
	otherTaskExec(t, database, "create table give_way_things (kind text)")
	holdSnapshot(t, database)
	conn := connectForTest(t, ctx, database)
	build := pgmigrate.Migration{
		Name: "give_way_things_kind", NonTransactional: true,
		SQL: "create index concurrently if not exists give_way_things_kind on give_way_things (kind)",
	}
	options := pgmigrate.ExecOptions{Before: func(ctx context.Context, on *pgx.Conn) error {
		if bound == "" {
			return nil
		}
		_, err := on.Exec(ctx, "select set_config('statement_timeout', $1, false)", bound)
		return err
	}}
	answered := make(chan error, 1)
	go func() { answered <- pgmigrate.Locking{}.ExecNonTransactionalWith(ctx, conn, build, nil, options) }()
	if bound == "" {
		pid := awaitIndexBuildPhase(t, database, build.Name, "waiting for old snapshots")
		otherTaskExec(t, database, fmt.Sprintf("select pg_cancel_backend(%d)", pid))
	}
	err := testwait.Receive(t, "the index build to end", answered)
	if !ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
		t.Fatalf("the index build ended with %v, want SQLSTATE 57014", err)
	}
	return err
}
