package delivery

import (
	"io/fs"
	"regexp"
	"slices"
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
		"20261229080704_pull_request_item_claims.up.sql":           claimTrigger.ReplaceAllString(up, ""),
		"20261229080705_pull_request_item_claim_triggers.up.sql":   strings.Join(claimTrigger.FindAllString(up, -1), ""),
		"20261229080704_pull_request_item_claims.down.sql":         dropped.ReplaceAllString(down, ""),
		"20261229080705_pull_request_item_claim_triggers.down.sql": strings.Join(dropped.FindAllString(down, -1), ""),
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

func TestTheItemClaimTriggersLockTheirTablesAndNoOther(t *testing.T) {
	t.Parallel()
	for _, file := range []struct{ name, mode, statement string }{
		{"up", "share row exclusive", "create"},
		{"down", "access exclusive", "drop"},
	} {
		t.Run(file.name, func(t *testing.T) {
			t.Parallel()
			held, err := fs.ReadFile(store.Migrations(), "migrations/20261229080705_pull_request_item_claim_triggers."+file.name+".sql")
			if err != nil {
				t.Fatal(err)
			}
			tables := func(named *regexp.Regexp, text string) []string {
				var names []string
				for _, found := range named.FindAllStringSubmatch(text, -1) {
					names = append(names, found[1])
				}
				slices.Sort(names)
				return slices.Compact(names)
			}
			locks, triggers, one := strings.Cut(string(held), "in "+file.mode+" mode nowait;\n")
			if !one || strings.Count(locks, "lock table ") != 1 {
				t.Fatalf("the migration does not begin with one lock of its tables in %s mode", file.mode)
			}
			locked := tables(regexp.MustCompile(`"public"\."(\w+)"`), locks)
			triggered := tables(regexp.MustCompile(`(?m)^`+file.statement+` trigger [^;]*? on public\.(\w+)`), triggers)
			if len(locked) == 0 || !slices.Equal(locked, triggered) {
				t.Errorf("the migration locks %v and %ss triggers on %v, want the same tables", locked, file.statement, triggered)
			}
		})
	}
}
