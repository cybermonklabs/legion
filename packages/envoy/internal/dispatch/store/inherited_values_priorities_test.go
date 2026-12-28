package store

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

type inheritedValuesRow struct {
	Key       string
	Priority  *int16
	Source    *string
	IDs       []string
	Revision  int64
	Inherited []string
	Origins   []string
}

// TestInheritedValuesNameOnlyThePrioritiesThatTheirPolicyShows holds dispatch_issue_inherited_values, which reads past
// every policy, to the policy on priority_nodes. The function without that rule, which the down file restores, is the
// control: it says what each caller would read, and that it names priorities to a limited member.
func TestInheritedValuesNameOnlyThePrioritiesThatTheirPolicyShows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	system := openTestStore(t)
	seedHiddenInheritance(t, system)
	request, err := OpenRequestPool(ctx, system.Pool)
	if err != nil {
		t.Fatal(err)
	}

	rule, err := RowSecurityPredicate(RowSecurityClasses, "priority_nodes", "n", requestRowViewer)
	if err != nil {
		t.Fatal(err)
	}
	const function = `dispatch_issue_inherited_values(text[], timestamptz)`
	var body string
	if err := system.Pool.QueryRow(ctx, `select prosrc from pg_proc where oid = $1::text::regprocedure`, function).Scan(&body); err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(body, "(not s.request or "+rule+")"); got != 2 {
		t.Errorf("%s holds the rule of the policy on priority_nodes %d times, want once for the present and once for a past time:\n%s", function, got, rule)
	}

	callers := []struct {
		name  string
		ctx   context.Context
		q     Queryer
		shown bool
		keys  []string
	}{
		{"the owner", ctx, system.Pool, true, []string{"PRIV-1", "PUB-1"}},
		{"a full member inside the private project", WithViewer(ctx, Viewer{Person: "member@example.com", Sees: []string{"PRIV", "PUB"}, Open: true}), request, true, []string{"PRIV-1", "PUB-1"}},
		{"a full member outside it", WithViewer(ctx, Viewer{Person: "outsider@example.com", Sees: []string{"PUB"}, Open: true}), request, true, []string{"PUB-1"}},
		{"a limited member of both projects", WithViewer(ctx, Viewer{Person: "limited@example.com", Sees: []string{"PRIV", "PUB"}}), request, false, []string{"PRIV-1", "PUB-1"}},
		{"a limited member of the public project", WithViewer(ctx, Viewer{Person: "limited@example.com", Sees: []string{"PUB"}}), request, false, []string{"PUB-1"}},
		{"a viewer who sees no project", WithViewer(ctx, Viewer{}), request, false, []string{}},
	}
	cuts := map[string]*string{"now": nil, "at a past time": new("2026-12-25 11:00:00+00")}
	read := func(caller context.Context, q Queryer, cut *string) []inheritedValuesRow {
		t.Helper()
		rows, err := q.Query(caller, `select issue_key, priority, priority_source, ids, revision, inherited, origins
			from dispatch_issue_inherited_values(array['PUB-1', 'PRIV-1'], $1::timestamptz) order by issue_key`, cut)
		if err != nil {
			t.Fatal(err)
		}
		values, err := pgx.CollectRows(rows, pgx.RowToStructByPos[inheritedValuesRow])
		if err != nil {
			t.Fatal(err)
		}
		return values
	}
	values := map[string][]inheritedValuesRow{}
	for _, caller := range callers {
		var nodes []string
		if err := caller.q.QueryRow(caller.ctx, `select coalesce(array_agg(id order by id), '{}') from priority_nodes`).Scan(&nodes); err != nil {
			t.Fatal(err)
		}
		if (len(nodes) != 0) != caller.shown {
			t.Errorf("the policy shows %s the priorities %v, want some: %t", caller.name, nodes, caller.shown)
		}
		for when, cut := range cuts {
			rows := read(caller.ctx, caller.q, cut)
			for _, row := range rows {
				for _, id := range slices.Concat(row.IDs, row.Inherited, row.Origins) {
					if !slices.Contains(nodes, id) {
						t.Errorf("%s reads the priority %s %s from %s, and the policy shows %v", caller.name, id, when, row.Key, nodes)
					}
				}
			}
			values[caller.name+" "+when] = rows
		}
	}

	execFixture(t, ctx, system, "restore the function without the rule", readMigrationText(t, "20261227153400_inherited_values_hold_priorities.down.sql"))
	for _, caller := range callers {
		for when, cut := range cuts {
			want := read(caller.ctx, caller.q, cut)
			keys, named := []string{}, false
			for index := range want {
				row := &want[index]
				keys = append(keys, row.Key)
				if row.Priority == nil {
					t.Errorf("%s reads no numeric priority of %s %s, so the comparison proves nothing of it", caller.name, row.Key, when)
				}
				named = named || len(row.IDs) != 0 && len(row.Inherited)+len(row.Origins) != 0 && row.Revision != 0
				if !caller.shown {
					row.IDs, row.Inherited, row.Origins, row.Revision = []string{}, []string{}, []string{}, 0
				}
			}
			if !slices.Equal(keys, caller.keys) || named != (len(caller.keys) != 0) {
				t.Errorf("without the rule %s reads %v %s and names priorities: %t; want %v, named wherever there is one", caller.name, keys, when, named, caller.keys)
			}
			if got := values[caller.name+" "+when]; !reflect.DeepEqual(got, want) {
				t.Errorf("%s reads %+v %s, want %+v", caller.name, got, when, want)
			}
		}
	}
}
