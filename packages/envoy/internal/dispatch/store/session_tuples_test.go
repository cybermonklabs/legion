package store

import (
	"fmt"
	"testing"

	"github.com/jackc/pgerrcode"
)

func openSessionTuplesStore(t *testing.T) (*Store, RowSecurityList) {
	t.Helper()
	database := openTestStore(t)
	classes := graphPropagationClasses()
	installPropagation(t, database, classes, graphRowSecurityTables...)
	setSessionHistory(t, database, "-infinity")
	for _, project := range []string{"ALPHA", "BETA"} {
		plant(t, database, "projects", map[string]any{"key": project})
	}
	applySessionTuplesControl(t, database, classes)
	return database, classes
}

func sessionTupleNode(t *testing.T, database *Store, kind, id string) {
	t.Helper()
	changeRow(t, database, `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		values ($1::text, $2::text, $1::text, 'project', 'live', now(), '{"kind":"user","id":"carol"}', 0)`, kind, id)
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

func TestSessionTuplesProof07TupleThenNodeThenFirstRow(t *testing.T) {
	database, _ := openSessionTuplesStore(t)
	sessionTupleSeed(t, database, "late-row", 0, 1, 0)
	sessionTupleNode(t, database, "session", "late-row")
	if _, err := RecordSessionUse(t.Context(), database.Pool, SessionUse{Session: "late-row", Person: "carol"}); err != nil {
		t.Fatal(err)
	}
	requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from graph_tuples t where from_kind='session' and from_id='late-row'`),
		`{"project_key":null,"owner":"session:late-row","parties":["person:carol"]}`)
}

func TestSessionTuplesProof11AbsentSessionBelongsToNobody(t *testing.T) {
	database, classes := openSessionTuplesStore(t)
	sessionTupleSeed(t, database, "absent", 1, 0, 0)
	requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from graph_tuples t where to_kind='session' and to_id='absent'`),
		`{"target_owner_required":true,"target_parties":[]}`)
	for _, open := range []bool{false, true} {
		predicate, err := RowSecurityPredicate(classes, "graph_tuples", "t", RowSecurityViewer{Projects: "'{}'::text[]", Open: fmt.Sprint(open), Parties: "'{person:carol}'::text[]"})
		if err != nil {
			t.Fatal(err)
		}
		var readable int
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from graph_tuples t where to_kind='session' and to_id='absent' and (`+predicate+`)`).Scan(&readable); err != nil || readable != map[bool]int{false: 0, true: 1}[open] {
			t.Fatalf("full=%t reads %d absent-session tuples: %v", open, readable, err)
		}
	}
	sessionTupleNode(t, database, "session", "before-use")
	changeRow(t, database, `insert into graph_tuples(from_kind,from_id,kind,to_kind,to_id,at,who,source_event)
		values('session','before-use','part_of','project','ALPHA',now(),'{"kind":"user","id":"carol"}',0)`)
	sessionTupleUse(t, database, "before-use", "ALPHA")
	requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from graph_tuples t where from_kind='session' and from_id='before-use'`),
		`{"project_key":"ALPHA","target_project_keys":["ALPHA"],"target_owner_required":false}`)
	predicate, err := RowSecurityPredicate(classes, "graph_tuples", "t", RowSecurityViewer{Projects: "'{ALPHA}'::text[]", Open: "false", Parties: "'{}'::text[]"})
	if err != nil {
		t.Fatal(err)
	}
	var readable int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from graph_tuples t where from_id='before-use' and (`+predicate+`)`).Scan(&readable); err != nil || readable != 1 {
		t.Fatalf("limited project member reads %d placed tuples: %v", readable, err)
	}
}

func TestSessionTuplesMarksAreServerOnly(t *testing.T) {
	database := openTestStore(t)
	changeRow(t, database, `insert into session_tuple_marks(session_id) values('server-only')`)
	request, err := OpenRequestPool(t.Context(), database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	ctx := WithViewer(t.Context(), Viewer{Person: "carol", Open: true})
	for _, query := range []string{`select * from session_tuple_marks`, `update session_tuple_marks set done=1`, `delete from session_tuple_marks`, `insert into session_tuple_marks(session_id) values('request')`} {
		if _, err := request.Exec(ctx, query); !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
			t.Fatalf("request %s: %v, want 42501", query, err)
		}
	}
}
