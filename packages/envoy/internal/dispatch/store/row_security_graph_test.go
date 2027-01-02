//go:build testhooks

package store

import (
	"slices"
	"testing"
)

func TestGraphRowSecurityRendererActivatesOnlyItsOwnRelations(t *testing.T) {
	t.Parallel()
	classes := contentFinalRegistry()
	activateGraphRowSecurity(classes)
	for name := range droppedTables {
		delete(classes, name)
	}
	for name, table := range classes {
		switch table.Surface {
		case "", "content":
		case "relationships":
			if table.Activated != slices.Contains(graphRowSecurityRelations, name) {
				t.Errorf("%s is activated=%t in the fixed graph registry", name, table.Activated)
			}
		default:
			if table.Activated {
				t.Errorf("%s of the surface %s is activated in the fixed graph registry", name, table.Surface)
			}
		}
	}
	for _, name := range graphRowSecurityRelations {
		if classes[name].Unkeyed || !classes[name].Activated {
			t.Errorf("%s holds no stored protection in the fixed graph registry", name)
		}
	}
}

func fillTuples(t *testing.T, database *Store) {
	t.Helper()
	statement, err := RowSecurityClasses.fillStatement("graph_tuples")
	if err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, statement, "(0,0)", "(4294967295,0)")
}

// TestAFillGivesAMarkedValueTheKeysOfItsSource: a value keeps the home that it copied, so a stamp that took a marked value
// for a filled one would leave it with the owner that it got while its source was missing.
func TestAFillGivesAMarkedValueTheKeysOfItsSource(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	const writer = `{"kind":"user","id":"carol"}`
	changeRow(t, database, `insert into projects (key, name, default_assignee, visibility) values ('HIDE', 'Hidden', 'dave', 'private')`)
	node := func(id string) {
		changeRow(t, database, `insert into graph_nodes (kind, id, supertag, project_key, visibility, state, made_at, made_by, source_event)
			values ('risk', $1, 'risk', 'HIDE', 'project', 'live', now(), $2, 0)`, id, writer)
	}
	value := func(id string) {
		changeRow(t, database, `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			values ('risk', $1, 'status', 'value', 'open', now(), $2, 0)`, id, writer)
	}
	const (
		held   = `select jsonb_agg(distinct to_jsonb(t) - 'seq' - 'from_id' - 'at')::text from graph_tuples t where from_kind = 'risk'`
		marked = `select from_id from graph_tuples where target_project_keys && '{!,*}'`
	)
	node("early")
	value("early")
	want := readNames(t, database.Pool, held)
	value("late")
	if got := readNames(t, database.Pool, marked); !slices.Equal(got, []string{"late"}) {
		t.Fatalf("the values %q hold a marker, want the one whose source is missing", got)
	}
	node("late")
	fillTuples(t, database)
	if got := readNames(t, database.Pool, held); !slices.Equal(got, want) {
		t.Errorf("after the fill the values hold %q, want both as the one whose source came first: %q", got, want)
	}
	if got := readNames(t, database.Pool, marked); len(got) != 0 {
		t.Errorf("the values %q still hold a marker", got)
	}
}
