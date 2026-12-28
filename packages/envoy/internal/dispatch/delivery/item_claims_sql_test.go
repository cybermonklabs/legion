package delivery

import (
	"flag"
	"io/fs"
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var updateItemClaims = flag.Bool("update-item-claims", false, "write the migration of the item claims from its renderers")

func TestTheItemClaimMigrationIsItsRenderers(t *testing.T) {
	up, down, err := store.RowSecurityRepositoryItemsSQL()
	if err != nil {
		t.Fatal(err)
	}
	for direction, rendered := range map[string]string{"up": ItemClaimSQL() + up, "down": down + ItemClaimDownSQL()} {
		path := "migrations/20261226234600_pull_request_item_claims." + direction + ".sql"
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
