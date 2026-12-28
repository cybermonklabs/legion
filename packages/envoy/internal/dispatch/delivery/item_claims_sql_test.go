package delivery

import (
	"flag"
	"io/fs"
	"os"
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
			if string(held) != rendered {
				t.Errorf("%s differs from its renderers; regenerate with -run '^%s$' -update-item-claims", path, t.Name())
			}
		}
	}
}
