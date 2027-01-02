//go:build testhooks

package requests_test

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

const tiedComment = `md5('tied-comment-' || n)::uuid`

type tiedPerson struct {
	handler  http.Handler
	database *store.Store
	recorder *storetest.StatementArgsRecorder
	comments int
}

func newTiedPerson(t *testing.T, sessions, deliveries, written int) tiedPerson {
	t.Helper()
	recorder := &storetest.StatementArgsRecorder{}
	handler, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Tracer: recorder})
	open := apitest.CreateInteractionIssue(t, handler, "OPEN", "The issue every reader sees", "# Spec\n\nA passage.\n")
	apitest.CreateInteractionIssue(t, handler, "HIDE", "The issue of a private project", "# Spec\n\nA passage.\n")
	apitest.SeedExec(t, database, "the readers", `
		insert into people (email, member_kind) values ('alice', 'full'), ('bob', 'full'), ('carol', 'full')
		on conflict (email) do update set member_kind = excluded.member_kind`)
	apitest.SeedExec(t, database, "the private project", `update projects set owner = 'alice', visibility = 'private' where key = 'HIDE'`)
	apitest.SeedExec(t, database, "the person", `
		insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		values ('person', 'bob', 'person', 'project', 'live', '{}', now(), '{"kind":"user","id":"bob"}', 0) on conflict (kind, id) do nothing`)
	person := tiedPerson{handler: handler, database: database, recorder: recorder, comments: sessions*deliveries + written}
	apitest.SeedExec(t, database, "the comments", `
		insert into comments (id, issue_key, author, body)
		select `+tiedComment+`, $1, '{"kind":"user","id":"alice"}', 'Remark ' || n from generate_series(1, $2::int) n`, open.Key, person.comments)
	apitest.SeedExec(t, database, "what reached a session of his", `
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state)
		select `+tiedComment+`, 'session:tied-' || (1 + n % $1::int), 1, 'btw', 'tied-' || (1 + n % $1::int), 'sent'
		from generate_series(1, $1::int * $2::int) n`, sessions, deliveries)
	apitest.SeedExec(t, database, "what he wrote", `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		select 'comment', (`+tiedComment+`)::text, 'authored_by', 'person', 'bob', now(), '{"kind":"user","id":"alice"}', 0, true
		from generate_series($1::int + 1, $2::int) n`, sessions*deliveries, person.comments)
	apitest.SeedExec(t, database, "the owner of each session", `
		insert into session_owners (session_id, login) select 'tied-' || n, 'bob' from generate_series(1, $1::int) n`, sessions)
	person.tieEachSession(t, sessions, 1)
	return person
}

func (p tiedPerson) tieEachSession(t *testing.T, sessions, times int) {
	t.Helper()
	apitest.SeedExec(t, p.database, "a tie of each session to its person", `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		select 'session', 'tied-' || n, 'alias_of', 'person', 'bob', now(), '{"kind":"user","id":"bob"}', 0, true
		from generate_series(1, $1::int) n cross join generate_series(1, $2::int)`, sessions, times)
}

func (p tiedPerson) plans(t *testing.T, reader string, settings ...string) []json.RawMessage {
	t.Helper()
	apitest.VacuumUntilAllVisible(t, p.database, "graph_tuples")
	before := len(p.recorder.Matching("graph_tuples"))
	listed := apitest.DispatchRequest(t, p.handler, http.MethodGet, "/api/v1/people/bob/nodes", nil, reader)
	if page := apitest.DecodeBody[graph.PersonNodesForTest](t, listed); listed.Code != http.StatusOK || page.Total != p.comments {
		t.Fatalf("%s reads bob's list: status=%d total=%d, want %d", reader, listed.Code, page.Total, p.comments)
	}
	statements := p.recorder.Matching("graph_tuples")[before:]
	if len(statements) == 0 {
		t.Fatalf("%s's read ran no statement over the ties", reader)
	}
	plans := make([]json.RawMessage, 0, len(statements))
	for _, statement := range statements {
		plans = append(plans, explaintest.AnalyzedPlanUnder(t, t.Context(), p.database.Pool, statement.SQL, settings, statement.Args...))
	}
	return plans
}

// Each write that a session proves states its tie to its person again, so a person's sessions hold
// many equal ties, and a list that visits each of them slows with every write. The bound rests on the
// ties that stand as well as on the first count, since a nested loop can read one tie many times
// where each session holds one, and a bound on that count alone would then allow each repeated tie.
func TestThePersonNodesVisitNoRepeatedTie(t *testing.T) {
	t.Parallel()
	const sessions, repeats = 60, 40
	person := newTiedPerson(t, sessions, 1, 0)
	readers := []string{"alice", "carol"}
	tiesRead := func(reader string) float64 {
		t.Helper()
		var most float64
		for _, plan := range person.plans(t, reader, "set local enable_seqscan = off") {
			var visited float64
			for _, read := range explaintest.ScanReads(t, plan) {
				if read.Relation == "graph_tuples" {
					visited += read.RowsRead
				}
			}
			most = max(most, visited)
		}
		return most
	}

	const standing = float64(sessions)
	once := map[string]float64{}
	for _, reader := range readers {
		once[reader] = tiesRead(reader)
	}
	person.tieEachSession(t, sessions, repeats-1)
	for _, reader := range readers {
		if repeated := tiesRead(reader); once[reader] == 0 || repeated > 2*min(once[reader], standing) {
			t.Errorf("a statement of %s's list visits %.0f ties where each session holds one and %.0f where each holds %d, want at most twice as many, and at most twice the %.0f that stand",
				reader, once[reader], repeated, repeats, standing)
		}
	}
}

// TestThePersonNodesReadTheirTiesFromOneIndex holds a person's sessions and what the person wrote to
// graph_tuples_person_nodes_in alone, with no visit to the table, in the plan
// that PostgreSQL makes under the server's own settings: a visit for each of them is most of what the
// longest list costs from disk. Without the index each is visited, which is the test's control.
func TestThePersonNodesReadTheirTiesFromOneIndex(t *testing.T) {
	t.Parallel()
	const sessions, deliveries, written, others = 20, 50, 200, 10_000
	const index = "graph_tuples_person_nodes_in"
	person := newTiedPerson(t, sessions, deliveries, written)
	apitest.SeedExec(t, person.database, "the ties of other people", `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		select 'comment', gen_random_uuid()::text, (array['authored_by', 'mentions', 'anchored_to'])[1 + n % 3],
		       (array['person', 'issue', 'issue'])[1 + n % 3], 'other-' || n, now(), '{"kind":"user","id":"alice"}', 0, true
		from generate_series(1, $1::int) n`, others)
	read := func(reader string) (indexed, visited float64, outlines string) {
		t.Helper()
		for _, plan := range person.plans(t, reader) {
			for _, scan := range explaintest.ScanReads(t, plan) {
				switch {
				case scan.Relation != "graph_tuples":
				case scan.Node.Type == "Index Only Scan" && scan.Node.Index == index:
					indexed += scan.RowsRead
					visited += scan.Node.HeapFetches
				default:
					visited += scan.RowsRead
				}
			}
			outlines += "\n" + explaintest.Outline(t, plan)
		}
		return indexed, visited, outlines
	}

	readers := []string{"alice", "carol"}
	for _, reader := range readers {
		if indexed, visited, plans := read(reader); indexed < written+sessions || visited > 0 {
			t.Errorf("%s's list reads %.0f ties from %s and visits %.0f in the table, want each of the %d comments that he wrote and the newest tie of each of the %d sessions from the index alone:%s",
				reader, indexed, index, visited, written, sessions, plans)
		}
	}
	apitest.SeedExec(t, person.database, "no index", `drop index `+index)
	for _, reader := range readers {
		if _, visited, plans := read(reader); visited < written {
			t.Errorf("without %s %s's list visits %.0f ties in the table, want at least %d, so the test would not notice a lost index:%s",
				index, reader, visited, written, plans)
		}
	}
}

func TestThePersonNodesKeepTheirIndexesUnderRowPolicies(t *testing.T) {
	t.Parallel()
	person := newTiedPerson(t, 4, 5, 20)
	before := len(person.recorder.Matching("graph_tuples"))
	listed := apitest.DispatchRequest(t, person.handler, http.MethodGet, "/api/v1/people/bob/nodes", nil, "carol")
	apitest.RequireTaken(t, "carol reads bob's list", listed, http.StatusOK)
	statements := person.recorder.Matching("graph_tuples")[before:]
	if len(statements) < 2 {
		t.Fatalf("carol's read ran %d statements over the ties, want the one that finds bob and the one that lists", len(statements))
	}
	request := storetest.Request(t, person.database)
	judged, sent := storetest.WithOwnRequestStatements(t.Context())
	judged = store.WithViewer(judged, store.Viewer{Person: "carol", Sees: []string{"OPEN"}, Open: true})
	for _, statement := range statements {
		answers := map[*store.Pool][][]any{}
		for pool, ctx := range map[*store.Pool]context.Context{person.database.Pool: t.Context(), request.Pool: judged} {
			rows, err := pool.Query(ctx, statement.SQL, statement.Args...)
			if err != nil {
				t.Fatalf("send a statement of carol's read: %v", err)
			}
			answers[pool], err = pgx.CollectRows(rows, func(row pgx.CollectableRow) ([]any, error) { return row.Values() })
			if err != nil {
				t.Fatalf("read a statement of carol's read: %v", err)
			}
		}
		if got, want := answers[request.Pool], answers[person.database.Pool]; !reflect.DeepEqual(got, want) {
			t.Errorf("as the role of requests a statement answers %v, want the owner's answer, %v:\n%s", got, want, statement.SQL)
		}
	}
	for _, fault := range sent.LostIndexes(t) {
		if fault.Function == "" && fault.SQL != "begin" && fault.SQL != "commit" {
			t.Error(fault)
		}
	}
}
