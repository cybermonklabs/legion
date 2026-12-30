package store

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/aborttest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestARequestStatementKeepsItsConnectionWhenItsClientLeaves(t *testing.T) {
	database := openTestStore(t)
	for _, row := range []struct {
		name string
		args []any
	}{
		{"a statement sent with its viewer", nil},
		{"a statement in a transaction of its own, for its execution mode", []any{pgx.QueryExecModeExec}},
	} {
		t.Run(row.name, func(t *testing.T) {
			pool := requestPoolOfOne(t, database)
			warmConnections(t, pool.pool, 1)
			before := pool.pool.Stat().NewConnsCount()
			marker := "request statement abort, " + row.name
			request := aborttest.Serve(t, func(ctx context.Context) error {
				_, err := pool.Exec(WithViewer(ctx, Viewer{}), "select pg_sleep(30) /* "+marker+" */", row.args...)
				return err
			})
			backend := awaitRunning(t, database.Pool, marker, false, 1, request)[0]
			request.End()
			requireKeptByTheAbort(t, pool.pool, backend, before, request.Answer(t, "the request's aborted statement"))
			requireNextOutsideTheSnapshot(t, pool.pool, backend, before)
		})
	}
}

func TestARequestStatementWhoseClientLeftBeforeItsCommitStoresNothing(t *testing.T) {
	database := openTestStore(t)
	for _, statement := range []string{`create table statement_abort (id int)`, `grant select, insert on statement_abort to ` + RequestRole} {
		execFixture(t, context.Background(), database, "seed the table the statement writes", statement)
	}
	pool := requestPoolOfOne(t, database)
	warmConnections(t, pool.pool, 1)
	before := pool.pool.Stat().NewConnsCount()
	wrote := make(chan uint32, 1)
	request := aborttest.Serve(t, func(ctx context.Context) error {
		ctx = WithViewer(ctx, Viewer{})
		_, settings, err := pool.route(ctx)
		if err != nil {
			return err
		}
		statement, end, err := pool.startViewed(ctx, settings, `insert into statement_abort values (1) returning pg_backend_pid()`, []any{pgx.QueryExecModeExec})
		if err != nil {
			return err
		}
		rows, err := statement.Query()
		if err != nil {
			return end(err)
		}
		backend, err := pgx.CollectExactlyOneRow(rows, pgx.RowTo[uint32])
		if err != nil {
			return end(err)
		}
		wrote <- backend
		<-ctx.Done()
		return end(nil)
	})
	backend := testwait.Receive(t, "the request's statement to write its row", wrote)
	request.End()
	err := request.Answer(t, "the statement whose client left")
	var notSent *CommitNotSentError
	if !errors.As(err, &notSent) || !errors.Is(err, context.Canceled) {
		t.Errorf("the statement answered %v (%T), want proof that no COMMIT was sent", err, err)
	}
	var rows int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from statement_abort`).Scan(&rows); err != nil || rows != 0 {
		t.Errorf("the table holds %d rows (%v), want none of a statement that did not commit", rows, err)
	}
	requireNextOutsideTheSnapshot(t, pool.pool, backend, before)
}
