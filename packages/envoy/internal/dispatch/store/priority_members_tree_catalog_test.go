package store

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// projectionLockOrderFaults reads the functions of the migrated database for what would let a marked
// recompute of priority_members deadlock: another function that locks rows for share, or a deferred
// trigger that updates issues, itself or through a function that it calls, after the recompute locked
// its targets' rows.
func projectionLockOrderFaults(t *testing.T, database *Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select p.proname, string_agg(p.prosrc, E'\n') from pg_proc p join pg_language l on l.oid = p.prolang
		where p.pronamespace = current_schema()::regnamespace and l.lanname in ('plpgsql', 'sql') group by p.proname`)
	if err != nil {
		t.Fatalf("read the functions: %v", err)
	}
	source := map[string]string{}
	var name, body string
	if _, err := pgx.ForEachRow(rows, []any{&name, &body}, func() error { source[name] = body; return nil }); err != nil {
		t.Fatalf("read the functions: %v", err)
	}
	locksForShare := regexp.MustCompile(`(?i)\bfor\s+share\b(?:\s+nowait\b)?`)
	updatesIssues := regexp.MustCompile(`(?i)\bupdate\s+(?:only\s+)?(?:public\s*\.\s*)?"?issues"?\b`)
	updates := map[string]bool{}
	var faults, unread []string
	for name, body := range source {
		for _, lock := range locksForShare.FindAllString(body, -1) {
			if name != "priority_members_recompute" || !strings.HasSuffix(strings.ToLower(lock), "nowait") {
				faults = append(faults, name+": "+lock)
			}
		}
		if updatesIssues.MatchString(body) {
			updates[name] = true
			unread = append(unread, name)
		}
	}
	if !locksForShare.MatchString(source["priority_members_recompute"]) {
		faults = append(faults, "priority_members_recompute: locks no row of its targets")
	}
	for len(unread) > 0 {
		calls := regexp.MustCompile(`(?i)\b` + regexp.QuoteMeta(unread[0]) + `\s*\(`)
		unread = unread[1:]
		for name, body := range source {
			if !updates[name] && calls.MatchString(body) {
				updates[name] = true
				unread = append(unread, name)
			}
		}
	}
	rows, err = database.Pool.Query(t.Context(), `
		select t.tgname, p.proname from pg_trigger t join pg_class c on c.oid = t.tgrelid join pg_proc p on p.oid = t.tgfoid
		where not t.tgisinternal and t.tgdeferrable and c.relnamespace = current_schema()::regnamespace`)
	if err != nil {
		t.Fatalf("read the deferred triggers: %v", err)
	}
	var trigger string
	if _, err := pgx.ForEachRow(rows, []any{&trigger, &name}, func() error {
		if updates[name] {
			faults = append(faults, trigger+": "+name+" updates issues")
		}
		return nil
	}); err != nil {
		t.Fatalf("read the deferred triggers: %v", err)
	}
	slices.Sort(faults)
	return faults
}

func TestOnlyThePriorityMembersRecomputeLocksRowsForShareAndNoDeferredTriggerUpdatesIssues(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, latestVersion)
	if faults := projectionLockOrderFaults(t, database); len(faults) != 0 {
		t.Fatalf("a marked recompute can deadlock through:\n%s", strings.Join(faults, "\n"))
	}
	if _, err := database.Pool.Exec(t.Context(), `
		create function planted_share() returns void language plpgsql as $$ begin perform 1 from issues for share; end $$;
		create function planted_update() returns void language sql as $$ update issues set status = status where false $$;
		create function planted_deferred() returns trigger language plpgsql as $$ begin perform planted_update(); return null; end $$;
		create constraint trigger planted_deferred after update on issues
			deferrable initially deferred for each row execute function planted_deferred();`); err != nil {
		t.Fatalf("plant a share lock and a deferred update: %v", err)
	}
	want := []string{"planted_deferred: planted_deferred updates issues", "planted_share: for share"}
	if faults := projectionLockOrderFaults(t, database); !slices.Equal(faults, want) {
		t.Errorf("with the planted faults the catalog gives %q, want %q", faults, want)
	}
}
