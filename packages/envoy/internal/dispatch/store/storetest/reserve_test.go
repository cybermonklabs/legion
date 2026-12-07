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

// rowReserve is a reserve of the row's own, of Open's template, keeping up to size databases
// ready, whose maker starts at once under t's connect end. It stops as t ends, which drops each
// database no Open of the row took. A row that must know which Open takes which database takes
// from one: the binary's other rows take from Open's own (opens) beside it.
func rowReserve(t *testing.T, size int) *reserve {
	t.Helper()
	ready(t)
	end, bounded := testdb.ConnectEnd(t)
	template, err := makeOpen(end, bounded)
	if err != nil {
		t.Fatalf("prepare template database %q: %v", openKey, err)
	}
	made := &reserve{}
	made.start(template, end, bounded, size)
	testcleanup.Add(t, made.stop)
	return made
}

// openThrough is Open taking from made where Open takes from opens.
func openThrough(t testing.TB, made *reserve) *store.Store {
	t.Helper()
	return openTemplate(t, openKey, makeOpen, resolveOpen, made)
}

// openTaken waits until made's maker holds a database ready, then opens a store through made
// (openThrough), and fails t unless the store is on the database that was the oldest ready: one
// that Open took from the maker. It answers the store and its database. A maker that stopped on an
// error fails t with the error.
func openTaken(t *testing.T, made *reserve) (*store.Store, string) {
	t.Helper()
	oldest := testwait.Until(t, "the row's maker to hold a database ready", func() (string, bool) {
		made.mu.Lock()
		defer made.mu.Unlock()
		if made.err != nil {
			t.Fatalf("the row's maker stopped: %v", made.err)
		}
		if len(made.ready) == 0 {
			return "none ready", false
		}
		return made.ready[0], true
	})
	database := openThrough(t, made)
	current := currentDatabase(t, database)
	if current != oldest {
		t.Fatalf("Open opened %s while its maker held %s ready; want it to take %s", current, oldest, oldest)
	}
	return database, current
}

// currentDatabase is the database database's store is on.
func currentDatabase(t *testing.T, database *store.Store) string {
	t.Helper()
	var current string
	if err := database.Pool.QueryRow(context.Background(), "select current_database()").Scan(&current); err != nil {
		t.Fatalf("read the database a store is on: %v", err)
	}
	return current
}

// migrationsOf is what schema_migrations on database's database records: how many versions, and
// the newest.
func migrationsOf(t *testing.T, database *store.Store) string {
	t.Helper()
	var count int
	var newest string
	if err := database.Pool.QueryRow(context.Background(), "select count(*), coalesce(max(version)::text, '') from schema_migrations").Scan(&count, &newest); err != nil {
		t.Fatalf("read the migrations a store's database records: %v", err)
	}
	return fmt.Sprintf("%d versions, the newest %s", count, newest)
}

// TestOpenMakesItsOwnDatabaseOnceItsMakerStopped: the maker stops at its first error, and each
// Open after makes its own database, as it does whenever none is ready. The row starts a reserve of
// its own on a template no server holds, whose first create fails on SQLSTATE 3D000, as one does
// whose template a sweep dropped, and waits until the maker has stopped on that error. An Open
// through that reserve (openThrough) must then return a store on a database of the test's own,
// dispatch_test_…, that holds what a clone of Open's template holds, with the reserve having made
// none and handed out none.
func TestOpenMakesItsOwnDatabaseOnceItsMakerStopped(t *testing.T) {
	t.Parallel()
	ready(t)
	end, bounded := testdb.ConnectEnd(t)
	missing := randomName(t, "storetest_no_such_template_")
	made := &reserve{}
	made.start(missing, end, bounded, 2)
	testcleanup.Add(t, made.stop)
	failure := testwait.Until(t, "the row's maker to stop on its first create, a copy of "+missing, func() (error, bool) {
		made.mu.Lock()
		defer made.mu.Unlock()
		return made.err, made.err != nil
	})
	var pgError *pgconn.PgError
	if !errors.As(failure, &pgError) || pgError.Code != "3D000" {
		t.Fatalf("the row's maker stopped on %v; want Postgres's refusal of a template that does not exist (SQLSTATE 3D000)", failure)
	}
	database := openThrough(t, made)
	current := currentDatabase(t, database)
	templates.Lock()
	template := templates.byKey[openKey].name
	templates.Unlock()
	reference := clone(t, template, nil, nil)
	made.mu.Lock()
	madeCount, taken, readyCount := made.made, made.taken, len(made.ready)
	made.mu.Unlock()
	if !strings.HasPrefix(current, "dispatch_test_") || madeCount != 0 || taken != 0 || readyCount != 0 {
		t.Fatalf("Open after its maker stopped is on %s, the maker having made %d, handed out %d and holding %d ready; want a database of the test's own, dispatch_test_…, and none made, handed out or ready", current, madeCount, taken, readyCount)
	}
	if got, want := migrationsOf(t, database), migrationsOf(t, reference); got != want {
		t.Fatalf("Open's own database %s after its maker stopped records %s; want what a clone of %s records, %s", current, got, template, want)
	}
	t.Logf("the maker stopped on %v, and Open made its own database %s, a clone of %s", failure, current, template)
}
