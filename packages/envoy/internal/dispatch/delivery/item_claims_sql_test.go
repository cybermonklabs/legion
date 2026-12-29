package delivery

import (
	"flag"
	"io/fs"
	"os"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var updateItemClaims = flag.Bool("update-item-claims", false, "write the migrations of the item claims from its renderers")

func TestTheItemClaimMigrationsAreTheirRenderers(t *testing.T) {
	columns, dropped := ItemClaimColumns()
	migrations, err := store.RowSecurityRepositoryItemMigrations(columns, dropped, ItemClaimSQL(), ItemClaimDownSQL())
	if err != nil {
		t.Fatal(err)
	}
	for _, migration := range migrations {
		for direction, rendered := range map[string]string{"up": migration.Up, "down": migration.Down} {
			path := "migrations/" + migration.Name + "." + direction + ".sql"
			if *updateItemClaims {
				if err := os.WriteFile("../store/"+path, []byte(rendered), 0o644); err != nil {
					t.Fatal(err)
				}
				continue
			}
			held, err := fs.ReadFile(store.Migrations(), path)
			if err != nil {
				t.Fatal(err)
			}
			if withoutReplaced(string(held)) != withoutReplaced(rendered) {
				t.Errorf("%s differs from its renderers; regenerate with -run '^%s$' -update-item-claims", path, t.Name())
			}
		}
	}
}

// withoutReplaced leaves out the functions that a later migration makes anew, whose renderers give the later text.
func withoutReplaced(sql string) string {
	for _, name := range replacedByRenames {
		sql = strings.Replace(sql, functionOf(sql, name), "", 1)
	}
	return sql
}

var updateRepositoryRenames = flag.Bool("update-repository-renames", false, "write the migration of the renamed repositories from its renderer")

func TestTheRepositoryRenamesMigrationIsItsRenderer(t *testing.T) {
	const path = "migrations/20261229034001_pull_requests_under_every_name.up.sql"
	rendered := RepositoryRenamesSQL()
	if *updateRepositoryRenames {
		if err := os.WriteFile("../store/"+path, []byte(rendered), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	held, err := fs.ReadFile(store.Migrations(), path)
	if err != nil {
		t.Fatal(err)
	}
	if string(held) != rendered {
		t.Errorf("%s differs from its renderer; regenerate with -run '^%s$' -update-repository-renames", path, t.Name())
	}
}
