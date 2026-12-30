package delivery

import (
	"io/fs"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var (
	claimTrigger  = regexp.MustCompile(`(?m)^create trigger [^;]*;\n`)
	claimFunction = regexp.MustCompile(`(?s)create (?:or replace )?function public\.(\w+)\([^;$]*\$\$.*?\$\$;\n`)
)

const (
	claimsMigration   = "20261229080704_pull_request_item_claims"
	triggersMigration = "20261229080705_pull_request_item_claim_triggers"
	namesMigration    = "20261230153144_pull_request_item_repository_names"
)

func itemClaimMigration(t *testing.T, name string) string {
	t.Helper()
	held, err := fs.ReadFile(store.Migrations(), "migrations/"+name+".sql")
	if err != nil {
		t.Fatal(err)
	}
	return string(held)
}

func claimFunctionsOf(texts ...string) map[string]string {
	functions := map[string]string{}
	for _, text := range texts {
		for _, found := range claimFunction.FindAllStringSubmatch(text, -1) {
			functions[found[1]] = found[0]
		}
	}
	return functions
}

func TestTheItemClaimMigrationsHoldTheirRenderers(t *testing.T) {
	t.Parallel()
	up, down := ItemClaimSQL(), ItemClaimDownSQL()
	dropped := regexp.MustCompile(`(?m)^drop trigger [^;]*;\n`)
	apart := func(text string) string {
		return claimFunction.ReplaceAllString(claimTrigger.ReplaceAllString(text, ""), "")
	}
	for _, file := range []struct{ name, held, rendered string }{
		{claimsMigration + ".up", apart(itemClaimMigration(t, claimsMigration+".up")), apart(up)},
		{triggersMigration + ".up", itemClaimMigration(t, triggersMigration+".up"), strings.Join(claimTrigger.FindAllString(up, -1), "")},
		{claimsMigration + ".down", itemClaimMigration(t, claimsMigration+".down"), dropped.ReplaceAllString(down, "")},
		{triggersMigration + ".down", itemClaimMigration(t, triggersMigration+".down"), strings.Join(dropped.FindAllString(down, -1), "")},
		{namesMigration + ".up", itemClaimMigration(t, namesMigration+".up"), ItemNamesSQL()},
		{namesMigration + ".down", itemClaimMigration(t, namesMigration+".down"), ItemNamesDownSQL()},
	} {
		if file.rendered == "" || !strings.Contains(file.held, file.rendered) {
			t.Errorf("%s does not hold what its renderers give", file.name)
		}
	}

	first, last := claimFunctionsOf(itemClaimMigration(t, claimsMigration+".up")), claimFunctionsOf(itemClaimMigration(t, namesMigration+".up"))
	for name, rendered := range claimFunctionsOf(up, ItemNamesSQL()) {
		held, replaced := last[name]
		if !replaced {
			held = first[name]
		}
		if held != rendered {
			t.Errorf("the newest migration that creates %s does not hold what its renderer gives:\n%s", name, rendered)
		}
	}
	restored := claimFunctionsOf(itemClaimMigration(t, namesMigration+".down"))
	for name := range last {
		if restored[name] != first[name] {
			t.Errorf("the down file does not put back the %s of before", name)
		}
	}
}

func TestTheItemClaimTriggersLockTheirTablesAndNoOther(t *testing.T) {
	t.Parallel()
	for _, file := range []struct{ name, mode, statement string }{
		{triggersMigration + ".up", "share row exclusive", "create"},
		{triggersMigration + ".down", "access exclusive", "drop"},
		{namesMigration + ".up", "share row exclusive", "create"},
		{namesMigration + ".down", "access exclusive", "drop"},
	} {
		t.Run(file.name, func(t *testing.T) {
			t.Parallel()
			tables := func(named *regexp.Regexp, text string) []string {
				var names []string
				for _, found := range named.FindAllStringSubmatch(text, -1) {
					names = append(names, found[1])
				}
				slices.Sort(names)
				return slices.Compact(names)
			}
			locks, triggers, one := strings.Cut(itemClaimMigration(t, file.name), "in "+file.mode+" mode nowait;\n")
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
