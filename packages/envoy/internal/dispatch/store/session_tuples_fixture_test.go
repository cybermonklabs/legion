package store

import (
	"testing"
)

func openSessionTuplesStore(t *testing.T) (*Store, RowSecurityList) {
	t.Helper()
	return withSessionTuples(t, openTestStore(t))
}

func withSessionTuples(t *testing.T, database *Store) (*Store, RowSecurityList) {
	t.Helper()
	classes := graphPropagationClasses()
	installPropagation(t, database, classes, graphRowSecurityTables...)
	setSessionHistory(t, database, "-infinity")
	for _, project := range []string{"ALPHA", "BETA"} {
		plant(t, database, "projects", map[string]any{"key": project})
	}
	applySessionTuplesControl(t, database, classes)
	return database, classes
}

func sessionTupleSeed(t *testing.T, database *Store, session string, incoming, outgoing, values int) {
	t.Helper()
	changeRow(t, database, `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		select 'person', 'carol', 'mentions', 'session', $1::text, '2026-12-27'::timestamptz + n * interval '1 microsecond', '{"kind":"user","id":"carol"}', 0
		from generate_series(1, $2::integer) n`, session, incoming)
	changeRow(t, database, `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		select 'session', $1::text, 'mentions', 'person', 'carol', '2026-12-27'::timestamptz + n * interval '1 microsecond', '{"kind":"user","id":"carol"}', 0
		from generate_series(1, $2::integer) n`, session, outgoing)
	changeRow(t, database, `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		select 'session', $1::text, 'attribute', 'value', n::text, now(), '{"kind":"user","id":"carol"}', 0
		from generate_series(1, $2::integer) n`, session, values)
}

func sessionTupleUse(t *testing.T, database *Store, session, project string) {
	t.Helper()
	settled, err := RecordSessionUse(t.Context(), database.Pool, SessionUse{Session: session, Person: "carol", Project: project, Projects: []string{project}, Broker: true})
	if err != nil || !settled {
		t.Fatalf("record session %s: settled=%t error=%v", session, settled, err)
	}
}

func sessionTupleMarked(t *testing.T, database *Store, session string) bool {
	t.Helper()
	var marked bool
	if err := database.Pool.QueryRow(t.Context(), "select "+SessionTuplesMarkedSQL("$1"), session).Scan(&marked); err != nil {
		t.Fatal(err)
	}
	return marked
}
