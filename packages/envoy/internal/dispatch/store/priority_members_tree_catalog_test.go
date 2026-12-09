package store

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// Follow calls as well as the trigger's own body: a deferred wrapper must not hide
// an issues update in a helper after a recompute has locked its target rows.
func projectionCatalogViolations(t *testing.T, db *Store) []string {
	t.Helper()
	ctx := context.Background()
	rows, err := db.Pool.Query(ctx, `
		select p.proname, p.prosrc from pg_proc p
		join pg_language l on l.oid = p.prolang
		where p.pronamespace = current_schema()::regnamespace
		  and l.lanname in ('plpgsql', 'sql') order by p.proname`)
	if err != nil {
		t.Fatalf("read projection function catalog: %v", err)
	}
	source := map[string]string{}
	for rows.Next() {
		var name, body string
		if err := rows.Scan(&name, &body); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		source[name] += body + "\n"
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	share := regexp.MustCompile(`(?i)\bfor\s+share\b(?:\s+nowait\b)?`)
	shareNowait := regexp.MustCompile(`(?i)^for\s+share\s+nowait$`)
	updatesIssues := regexp.MustCompile(`(?i)\bupdate\s+(?:only\s+)?(?:public\s*\.\s*)?"?issues"?\b`)
	writers := map[string]bool{}
	var violations []string
	for name, body := range source {
		for _, lock := range share.FindAllString(body, -1) {
			if name != "priority_members_recompute" || !shareNowait.MatchString(lock) {
				violations = append(violations, name+": "+lock)
			}
		}
		writers[name] = updatesIssues.MatchString(body)
	}
	if !share.MatchString(source["priority_members_recompute"]) {
		violations = append(violations, "priority_members_recompute: missing target row lock")
	}
	for grew := true; grew; {
		grew = false
		for name, body := range source {
			if writers[name] {
				continue
			}
			for callee, writes := range writers {
				if writes && regexp.MustCompile(`(?i)\b`+regexp.QuoteMeta(callee)+`\s*\(`).MatchString(body) {
					writers[name], grew = true, true
					break
				}
			}
		}
	}
	rows, err = db.Pool.Query(ctx, `
		select t.tgname, p.proname from pg_trigger t
		join pg_class c on c.oid = t.tgrelid join pg_proc p on p.oid = t.tgfoid
		where not t.tgisinternal and t.tgdeferrable
		  and c.relnamespace = current_schema()::regnamespace order by t.tgname`)
	if err != nil {
		t.Fatalf("read deferred trigger catalog: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var trigger, function string
		if err := rows.Scan(&trigger, &function); err != nil {
			t.Fatal(err)
		}
		if writers[function] {
			violations = append(violations, trigger+": "+function+" updates issues")
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	slices.Sort(violations)
	return violations
}

func TestOnlyThePriorityMembersRecomputeLocksTargetRowsAndNoDeferredTriggerUpdatesIssues(t *testing.T) {
	t.Parallel()
	db := openMigratedTestStore(t, latestVersion)
	if violations := projectionCatalogViolations(t, db); len(violations) != 0 {
		t.Fatalf("projection lock-order violations:\n%s", strings.Join(violations, "\n"))
	}
}

func TestTheProjectionCatalogFindsAnExtraShareLockAndADeferredIssuesWriter(t *testing.T) {
	t.Parallel()
	db := openMigratedTestStore(t, latestVersion)
	if _, err := db.Pool.Exec(t.Context(), `
		create function projection_test_share() returns void language plpgsql as $$
		begin perform 1 from issues for share; end $$;
		create function projection_test_update() returns void language sql as $$
			update issues set status = status where false
		$$;
		create function projection_test_deferred() returns trigger language plpgsql as $$
		begin perform projection_test_update(); return null; end $$;
		create constraint trigger projection_test_deferred after update on issues
		deferrable initially deferred for each row execute function projection_test_deferred();
	`); err != nil {
		t.Fatalf("plant catalog lock-order faults: %v", err)
	}
	want := []string{
		"projection_test_deferred: projection_test_deferred updates issues",
		"projection_test_share: for share",
	}
	if got := projectionCatalogViolations(t, db); !slices.Equal(got, want) {
		t.Fatalf("catalog found %v, want exactly %v", got, want)
	}
}
