package projectowners

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestMain runs the package's tests storetest.DefaultParallel at a time (SetDefaultParallel). Each
// test opens a database of its own (storetest.Open, or openBeforeProjectAccess's storetest.OpenFrom).
func TestMain(m *testing.M) {
	storetest.SetDefaultParallel()
	os.Exit(storetest.Main(m))
}

// openBeforeProjectAccess is a store this tree's runner migrated through the newest embedded
// migration below projectAccessVersion and no further (store.Migrations, store.Store.MigrateThrough), so
// a test can write rows the access migration then fills, as a deployment holds them before that
// release, and then apply the rest with database.Migrate.
func openBeforeProjectAccess(t *testing.T) *store.Store {
	t.Helper()
	entries, err := fs.ReadDir(store.Migrations(), "migrations")
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	before := 0
	for _, entry := range entries {
		digits, _, _ := strings.Cut(entry.Name(), "_")
		number, err := strconv.Atoi(digits)
		if err != nil {
			t.Fatalf("%s: %v", entry.Name(), err)
		}
		if number < projectAccessVersion && number > before {
			before = number
		}
	}
	if before == 0 {
		t.Fatalf("no migration sorts before %d", projectAccessVersion)
	}
	return storetest.OpenFrom(t, fmt.Sprintf("this tree's runner through %d (projectowners)", before), func(databaseURL string) error {
		ctx := context.Background()
		database, err := store.Open(ctx, databaseURL)
		if err != nil {
			return fmt.Errorf("open the database: %w", err)
		}
		defer database.Pool.Close()
		return database.MigrateThrough(ctx, before)
	})
}

// isSQLState is the store package's test helper of the same name: whether err is a Postgres error
// of code.
func isSQLState(err error, code string) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == code
}
