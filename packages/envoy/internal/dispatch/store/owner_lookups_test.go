package store

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"
)

// TestEverySecurityDefinerFunctionIsClassed (R1 of dispatch://INFRA-7328/spec): every SECURITY
// DEFINER function of schema public in a freshly migrated database is in exactly one of
// RowSecurityRules, OwnerLookups and OwnerMachinery, and every name the three lists hold is such a
// function. A function in no list fails, since a function that reads as the tables' owner and that
// nobody classed is an owner operation no route's declaration can name; so does a name the database
// does not hold, since a list that names a function nobody defines classes nothing; and so does an
// entry with no reason, since its class is then nobody's judgement.
func TestEverySecurityDefinerFunctionIsClassed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	rows, err := store.Pool.Query(ctx, `
		select distinct p.proname::text from pg_proc p
		where p.prosecdef and p.pronamespace = 'public'::regnamespace
		order by 1`)
	if err != nil {
		t.Fatalf("read the SECURITY DEFINER functions of schema public: %v", err)
	}
	var held []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("read a SECURITY DEFINER function's name: %v", err)
		}
		held = append(held, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the SECURITY DEFINER functions of schema public: %v", err)
	}
	listed := map[string][]string{}
	var unreasoned []string
	list := func(class, name, reason string) {
		listed[name] = append(listed[name], class)
		if strings.TrimSpace(reason) == "" {
			unreasoned = append(unreasoned, name+" ("+class+")")
		}
	}
	for _, function := range RowSecurityRules {
		list("RowSecurityRules", function.Name, function.Reason)
	}
	for _, lookup := range OwnerLookups {
		list("OwnerLookups", string(lookup.Rule), lookup.Reason)
	}
	for _, function := range OwnerMachinery {
		list("OwnerMachinery", function.Name, function.Reason)
	}
	var unclassed, twice []string
	for _, name := range held {
		switch classes := listed[name]; len(classes) {
		case 0:
			unclassed = append(unclassed, name)
		case 1:
		default:
			twice = append(twice, name+" ("+strings.Join(classes, ", ")+")")
		}
	}
	var stale []string
	for _, name := range slices.Sorted(maps.Keys(listed)) {
		if !slices.Contains(held, name) {
			stale = append(stale, name+" ("+strings.Join(listed[name], ", ")+")")
		}
	}
	shadows := 0
	for _, lookup := range OwnerLookups {
		if lookup.Shadow {
			shadows++
		}
	}
	t.Logf("the database holds %d SECURITY DEFINER functions of schema public; RowSecurityRules lists %d, OwnerLookups %d "+
		"(%d of them the as-of shadows' lookups) and OwnerMachinery %d",
		len(held), len(RowSecurityRules), len(OwnerLookups), shadows, len(OwnerMachinery))
	if len(unclassed) > 0 {
		t.Errorf("%d SECURITY DEFINER functions of schema public are in none of RowSecurityRules, OwnerLookups and OwnerMachinery:\n\t%s\n"+
			"Put each in RowSecurityRules where a row-security policy calls it, directly or through another; in "+
			"OwnerLookups where a request's statement calls it to read rows its caller may not see; and in OwnerMachinery "+
			"where no request's statement calls it by name.",
			len(unclassed), strings.Join(unclassed, "\n\t"))
	}
	if len(twice) > 0 {
		t.Errorf("%d SECURITY DEFINER functions are listed more than once:\n\t%s", len(twice), strings.Join(twice, "\n\t"))
	}
	if len(stale) > 0 {
		t.Errorf("%d listed names are no SECURITY DEFINER function of schema public in a migrated database:\n\t%s",
			len(stale), strings.Join(stale, "\n\t"))
	}
	if len(unreasoned) > 0 {
		t.Errorf("%d listed functions give no reason for their class:\n\t%s", len(unreasoned), strings.Join(unreasoned, "\n\t"))
	}
}
