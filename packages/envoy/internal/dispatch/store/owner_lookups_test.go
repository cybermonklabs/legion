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
// RowSecurityRules and OwnerLookups, and every name the two lists hold is such a function. A
// function in neither list fails, since a function that reads as the tables' owner and that nobody
// classed is an owner operation no route's declaration can name; so does a name the database does
// not hold, since a list that names a function nobody defines classes nothing.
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
	for _, name := range RowSecurityRules {
		listed[name] = append(listed[name], "RowSecurityRules")
	}
	for _, name := range OwnerLookups {
		listed[name] = append(listed[name], "OwnerLookups")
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
	t.Logf("the database holds %d SECURITY DEFINER functions of schema public; RowSecurityRules lists %d and OwnerLookups %d",
		len(held), len(RowSecurityRules), len(OwnerLookups))
	if len(unclassed) > 0 {
		t.Errorf("%d SECURITY DEFINER functions of schema public are in neither RowSecurityRules nor OwnerLookups:\n\t%s\n"+
			"Put each in RowSecurityRules where a row-security policy calls it, directly or through another, and in "+
			"OwnerLookups where a statement calls it to read rows its caller may not see.",
			len(unclassed), strings.Join(unclassed, "\n\t"))
	}
	if len(twice) > 0 {
		t.Errorf("%d SECURITY DEFINER functions are listed more than once:\n\t%s", len(twice), strings.Join(twice, "\n\t"))
	}
	if len(stale) > 0 {
		t.Errorf("%d listed names are no SECURITY DEFINER function of schema public in a migrated database:\n\t%s",
			len(stale), strings.Join(stale, "\n\t"))
	}
}
