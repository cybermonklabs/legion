package projectowners

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) {
	storetest.SetDefaultParallel()
	os.Exit(storetest.Main(m))
}

// beforeProjectAccess is a database this tree's runner migrated through the newest migration
// below projectAccessVersion. The tests clone it (openBeforeProjectAccess), and ownerlessAtHead
// copies it.
var beforeProjectAccess = &storetest.Built{
	Key:  "projectowners: this tree's runner through the migration before project access",
	From: storetest.Template1,
	Build: func(ctx context.Context, databaseURL string) error {
		before, err := versionBeforeProjectAccess()
		if err != nil {
			return err
		}
		database, err := store.Open(ctx, databaseURL)
		if err != nil {
			return fmt.Errorf("open the database: %w", err)
		}
		storetest.WithBuildDeadline(database)
		defer database.Pool.Close()
		return database.MigrateThrough(ctx, before)
	},
}

func openBeforeProjectAccess(t *testing.T) *store.Store {
	t.Helper()
	return storetest.OpenBuilt(t, *beforeProjectAccess)
}

// versionBeforeProjectAccess is the newest embedded migration numbered below projectAccessVersion.
func versionBeforeProjectAccess() (int, error) {
	entries, err := fs.ReadDir(store.Migrations(), "migrations")
	if err != nil {
		return 0, fmt.Errorf("read the embedded migrations: %w", err)
	}
	before := 0
	for _, entry := range entries {
		digits, _, _ := strings.Cut(entry.Name(), "_")
		number, err := strconv.Atoi(digits)
		if err != nil {
			return 0, fmt.Errorf("%s: %w", entry.Name(), err)
		}
		if number < projectAccessVersion && number > before {
			before = number
		}
	}
	if before == 0 {
		return 0, fmt.Errorf("no migration sorts before %d", projectAccessVersion)
	}
	return before, nil
}
