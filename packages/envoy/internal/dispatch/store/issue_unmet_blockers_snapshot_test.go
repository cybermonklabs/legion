//go:build testhooks

package store

import (
	"regexp"
	"slices"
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
	for _, rule := range []string{"issue_unmet_blockers", "issue_planned_blocker_delivery_enabled", "issue_unmet_planned_blockers"} {
		if !reached[rule] {
			t.Errorf("the walk from IssueUnmetBlockersOf did not reach %s", rule)
		}
	}
}
