package delivery

import (
	"io/fs"
	"regexp"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var claimTrigger = regexp.MustCompile(`(?m)^create trigger [^;]*;\n`)

func TestTheItemClaimMigrationsHoldTheirRenderers(t *testing.T) {
	t.Parallel()
	up, down := ItemClaimSQL(), ItemClaimDownSQL()
	dropped := regexp.MustCompile(`(?m)^drop trigger [^;]*;\n`)
	for name, rendered := range map[string]string{
		"20261226234600_pull_request_item_claims.up.sql":           claimTrigger.ReplaceAllString(up, ""),
		"20261226234601_pull_request_item_claim_triggers.up.sql":   strings.Join(claimTrigger.FindAllString(up, -1), ""),
		"20261226234600_pull_request_item_claims.down.sql":         dropped.ReplaceAllString(down, ""),
		"20261226234601_pull_request_item_claim_triggers.down.sql": strings.Join(dropped.FindAllString(down, -1), ""),
	} {
		held, err := fs.ReadFile(store.Migrations(), "migrations/"+name)
		if err != nil {
			t.Fatal(err)
		}
		if rendered == "" || !strings.Contains(string(held), rendered) {
			t.Errorf("%s does not hold what its renderers give", name)
		}
	}
}
