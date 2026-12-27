package storetest

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Twin answers a store on a copy of database as it stands now: a database of the test's own made
// by a file copy of database's files (cloneStatement), dropped after t ends, as Open's clone is.
// pgvector draws each HNSW element's level at random, so only a copy of a graph's files holds the
// same graph: a test that compares a database with one that took other writes from the same state
// (the meaning arms' twin, the store README's "The hidden-owner rule and its test") copies it with
// Twin before those writes, and the two then differ by those writes alone.
//
// CREATE DATABASE refuses a template another session is connected to (SQLSTATE 55006), so Twin
// first closes every connection of database's pool and of each of pools, the pools of a server
// over the same database among them (store.Pool.Reset), then waits until no session is connected
// to database and copies it; a copy that a session connecting between the wait and the copy
// refuses is tried again. A session that stays connected, a connection held by the code under test
// or a worker that keeps reconnecting, fails t at the shared wait's give-up, naming each session.
func Twin(t testing.TB, database *store.Store, pools ...*store.Pool) *store.Store {
	t.Helper()
	ready(t)
	ctx := context.Background()
	var name string
	if err := database.Pool.QueryRow(ctx, `select current_database()`).Scan(&name); err != nil {
		t.Fatalf("read the database to copy: %v", err)
	}
	copyName := newPrivateDatabaseName(t, testDatabasePrefix)
	testwait.Until(t, "no session connected to "+name+", so it can be copied (the sessions last read)", func() (string, bool) {
		database.Pool.Reset()
		for _, pool := range pools {
			pool.Reset()
		}
		sessions, err := sessionsOn(ctx, name)
		if err != nil {
			t.Fatalf("read the sessions connected to %s: %v", name, err)
		}
		if sessions != "" {
			return sessions, false
		}
		err = adminExec(t, cloneStatement(copyName, name), nil)
		var pgError *pgconn.PgError
		if errors.As(err, &pgError) && pgError.Code == "55006" {
			return pgError.Message, false
		}
		if err != nil {
			t.Fatalf("copy %s: %v", name, err)
		}
		return "", true
	})
	testcleanup.Add(t, func() { dropDatabase(copyName) })
	end, bounded := testdb.ConnectEnd(t)
	if err := productionSettings(end, bounded, copyName, "the copy "+copyName, nil); err != nil {
		t.Fatal(err)
	}
	t.Logf("storetest: %s copied from %s", copyName, name)
	copied, err := store.Open(ctx, testdb.WithConnectDeadline(t, databaseURL(shared.server, copyName)))
	if err != nil {
		t.Fatalf("open the copy %s: %v", copyName, err)
	}
	closeThroughTheSharedWait(t, "the copy's pool", copied.Pool)
	return withTestDeadline(t, copied)
}

// sessionsOn names each session connected to the database name, by its pid, application name,
// state and query, one a line, or answers "" where none is.
func sessionsOn(ctx context.Context, name string) (string, error) {
	rows, err := shared.admin.Query(ctx, `select format('pid %s (%s) %s: %s', pid, application_name, coalesce(state, ''), left(query, 200))
		from pg_stat_activity where datname = $1 and pid <> pg_backend_pid()`, name)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var sessions []string
	for rows.Next() {
		var session string
		if err := rows.Scan(&session); err != nil {
			return "", err
		}
		sessions = append(sessions, session)
	}
	if err := rows.Err(); err != nil {
		return "", fmt.Errorf("list the sessions: %w", err)
	}
	return strings.Join(sessions, "\n"), nil
}
