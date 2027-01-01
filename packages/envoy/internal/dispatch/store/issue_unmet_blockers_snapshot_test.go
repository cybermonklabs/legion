//go:build testhooks

package store

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

var calledFunction = regexp.MustCompile(`([a-z_][a-z0-9_]*)\s*\(`)

// TestTheUnmetBlockersAreJudgedInOneSnapshot: a checked admission reads its blockers' links and
// delivery facts in the one statement of IssueUnmetBlockersOf, and a delivery write takes no lock
// against it. PostgreSQL gives a VOLATILE function a snapshot of its own for each statement in it,
// so one such function would let the admission judge a mix of two states.
func TestTheUnmetBlockersAreJudgedInOneSnapshot(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	called := func(text string) []string {
		var names []string
		for _, match := range calledFunction.FindAllStringSubmatch(text, -1) {
			names = append(names, match[1])
		}
		return names
	}
	reached := map[string]bool{}
	for next := called(IssueUnmetBlockersOf("$1") + "\n" + TaskAdmissionBlockersQuery("$1")); len(next) > 0; {
		rows, err := database.Pool.Query(t.Context(), `
			select p.proname, p.provolatile = 'v',
			       case when l.lanname in ('sql', 'plpgsql') then pg_get_functiondef(p.oid) else '' end
			from pg_proc p join pg_language l on l.oid = p.prolang
			where p.proname = any($1::text[]) and pg_function_is_visible(p.oid)`, next)
		if err != nil {
			t.Fatal(err)
		}
		next = nil
		var name, body string
		var volatile bool
		if _, err := pgx.ForEachRow(rows, []any{&name, &volatile, &body}, func() error {
			reached[name] = true
			if volatile {
				t.Errorf("%s is VOLATILE, so the statement that judges an admission's blockers reads more than one snapshot", name)
			}
			next = append(next, called(body)...)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		next = slices.DeleteFunc(next, func(name string) bool { return reached[name] })
	}
	for _, rule := range []string{"issue_unmet_blockers", "issue_planned_blocker_delivery_enabled", "issue_unmet_planned_blockers", "issue_blocker_deliveries"} {
		if !reached[rule] {
			t.Errorf("the walk from IssueUnmetBlockersOf did not reach %s", rule)
		}
	}
}

// TestTheDeliveryFunctionJudgesByTheSharedMergeTarget: issue_blocker_deliveries holds a copy of
// AttributedPullRequestMergeTargetJoin, which task readiness and the finalized writer read in Go. A
// blocker and a task that waits on it would settle at different merges where the two differ. The
// function is stable: it reads tables, so an immutable one could answer from an earlier state. Its
// two settings count too, since `create or replace` drops a SET clause that the new text leaves out:
// without the plan setting PostgreSQL plans the rule again for the first calls of each connection, and
// without the path the function reads whatever table of that name its caller's path finds first.
func TestTheDeliveryFunctionJudgesByTheSharedMergeTarget(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	var stable bool
	var body string
	var settings []string
	if err := database.Pool.QueryRow(t.Context(), `
		select provolatile = 's', prosrc, coalesce(proconfig, '{}')
		from pg_proc where oid = 'issue_blocker_deliveries(text[])'::regprocedure`).Scan(&stable, &body, &settings); err != nil {
		t.Fatal(err)
	}
	if !stable {
		t.Error("issue_blocker_deliveries is not STABLE")
	}
	for _, setting := range []string{"plan_cache_mode=force_generic_plan", "search_path=pg_catalog, public, pg_temp"} {
		if !slices.Contains(settings, setting) {
			t.Errorf("issue_blocker_deliveries has the settings %q, want %s among them", settings, setting)
		}
	}
	words := func(text string) string { return strings.Join(strings.Fields(text), " ") }
	if !strings.Contains(words(body), words(AttributedPullRequestMergeTargetJoin)) {
		t.Errorf("issue_blocker_deliveries follows a merge by another rule than AttributedPullRequestMergeTargetJoin: "+
			"replace the function in a new migration with this join in it:\n%s", AttributedPullRequestMergeTargetJoin)
	}
}
