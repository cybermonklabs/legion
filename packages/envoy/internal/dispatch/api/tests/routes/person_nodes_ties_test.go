//go:build testhooks

package routes_test

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

const insertTie = `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted) `

type personPageReads struct {
	handler  http.Handler
	database *store.Store
	recorder *storetest.StatementArgsRecorder
	open     string
	hidden   string
}

func newPersonPageReads(t *testing.T, persons ...string) personPageReads {
	t.Helper()
	recorder := &storetest.StatementArgsRecorder{}
	handler, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Tracer: recorder})
	reads := personPageReads{handler: handler, database: database, recorder: recorder}
	reads.open = apitest.CreateInteractionIssue(t, handler, "OPEN", "The issue every reader sees", "# Spec\n\nA passage.\n").Key
	reads.hidden = apitest.CreateInteractionIssue(t, handler, "HIDE", "The issue of a private project", "# Spec\n\nA passage.\n").Key
	apitest.SeedExec(t, database, "the readers", `
		insert into people (email, member_kind) values ('alice', 'full'), ('carol', 'full')
		on conflict (email) do update set member_kind = excluded.member_kind`)
	apitest.SeedExec(t, database, "the persons", `
		insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		select 'person', login, 'person', 'project', 'live', '{}', now(), '{"kind":"user","id":"alice"}', 0 from unnest($1::text[]) login
		on conflict (kind, id) do nothing`, persons)
	return reads
}

func (r personPageReads) hideTheProject(t *testing.T) {
	t.Helper()
	apitest.SeedExec(t, r.database, "the private project", `update projects set owner = 'alice', visibility = 'private' where key = 'HIDE'`)
}

func (r personPageReads) deliverComments(t *testing.T, login, issue string, hours, anHour, firstSession, sessions int) {
	t.Helper()
	apitest.SeedExec(t, r.database, "the comments that reached "+login, `
		insert into comments (id, issue_key, author, body, created_at)
		select md5($2 || '-' || n)::uuid, $1, '{"kind":"user","id":"alice"}', 'Remark ' || n, timestamptz '2026-11-01T00:10:00Z' + (n - 1) / $4::int * interval '1 hour'
		from generate_series(1, $3::int * $4::int) n on conflict (id) do nothing`, issue, login, hours, anHour)
	apitest.SeedExec(t, r.database, "their deliveries", insertTie+`
		select 'comment', md5($1 || '-' || n)::uuid::text, 'delivered_to', 'session', $1 || '-' || $4::int + n % $3::int, now(), '{"kind":"user","id":"alice"}', 0, true
		from generate_series(1, $2::int) n`, login, hours*anHour, sessions, firstSession)
}

func (r personPageReads) writeAsks(t *testing.T, login string, count int) {
	t.Helper()
	apitest.SeedExec(t, r.database, "asks, which no list shows, by "+login, insertTie+`
		select 'ask', 'of-' || $1 || '-' || n, 'authored_by', 'person', $1, now(), '{"kind":"user","id":"alice"}', 0, true from generate_series(1, $2::int) n`, login, count)
}

func (r personPageReads) tieSessions(t *testing.T, firstSession, sessions, times int, logins ...string) {
	t.Helper()
	apitest.SeedExec(t, r.database, "the ties of the sessions to their persons", insertTie+`
		select 'session', login || '-' || $4::int + n, 'alias_of', 'person', login, now(), '{"kind":"user","id":"alice"}', 0, true
		from unnest($1::text[]) login, generate_series(0, $2::int - 1) n, generate_series(1, $3::int)`, logins, sessions, times, firstSession)
	for _, table := range []string{"person_nodes", "person_node_hours", "comments", "graph_nodes", "graph_tuples"} {
		apitest.VacuumUntilAllVisible(t, r.database, table)
	}
}

func (r personPageReads) rowsRead(t *testing.T, statements ...storetest.RecordedStatement) (map[string]float64, string) {
	t.Helper()
	read, outlines := map[string]float64{}, []string{}
	for _, statement := range statements {
		plan := explaintest.AnalyzedPlanUnder(t, t.Context(), r.database.Pool, statement.SQL, []string{"set local enable_seqscan = off"}, statement.Args...)
		for _, scan := range explaintest.ScanReads(t, plan) {
			read[scan.Relation] += scan.RowsRead
		}
		outlines = append(outlines, explaintest.Outline(t, plan))
	}
	return read, strings.Join(outlines, "\n")
}

func (r personPageReads) page(t *testing.T, login string, limit, offset, statements int) (*httptest.ResponseRecorder, map[string]float64, string) {
	t.Helper()
	before := len(r.recorder.Matching())
	listed := apitest.DispatchRequest(t, r.handler, http.MethodGet, fmt.Sprintf("/api/v1/people/%s/nodes?limit=%d&offset=%d", login, limit, offset), nil, "carol")
	ofTheList := slices.DeleteFunc(slices.Clone(r.recorder.Matching()[before:]), func(statement storetest.RecordedStatement) bool {
		return !strings.Contains(statement.SQL, "person_node_hours") && !strings.Contains(statement.SQL, graphstore.TupleAuthoredBy)
	})
	if len(ofTheList) != statements {
		t.Fatalf("the read of %s's page ran %d statements over what a person wrote, want %d", login, len(ofTheList), statements)
	}
	read, plans := r.rowsRead(t, ofTheList...)
	return listed, read, plans
}

func (r personPageReads) requireTheCountSeesATie(t *testing.T, login string) {
	t.Helper()
	read, plans := r.rowsRead(t, storetest.RecordedStatement{
		SQL: `select count(*) from graph_tuples where to_kind = 'person' and to_id = $1 and kind = 'alias_of'`, Args: []any{login},
	})
	if read["graph_tuples"] == 0 {
		t.Errorf("a read of %s's ties counts none, so the count would not notice a page that reads them:\n%s", login, plans)
	}
}

// TestAPageOfThePersonNodesVisitsItsOwnHoursAlone holds a page of a person's list to the entries of
// the hours it lies in, wherever in the list it is and however long the list is: the bounds are the
// same for a list of four days and for one of forty. Its total reads each hour once, and then it
// reads the hours of its own days, two at most. A bitmap scan counts a row in the index and in the
// table. The steps from one project of the person to the next read two hours more at most, here and
// in the question whether there is a page. It reads no tie and no node of a kind that the list
// never shows, so the ties that a session repeats and the asks that the person wrote cost it
// nothing.
func TestAPageOfThePersonNodesVisitsItsOwnHoursAlone(t *testing.T) {
	t.Parallel()
	const anHour, limit, sessions, repeats, asks = 3, 20, 60, 40, 100
	hours := map[string]int{"short": 4 * 24, "long": 40 * 24}
	reads := newPersonPageReads(t, "short", "long")
	for login, count := range hours {
		reads.deliverComments(t, login, reads.open, count, anHour, 0, sessions)
		reads.writeAsks(t, login, asks)
	}
	requireItsOwnHours := func(when string) {
		t.Helper()
		for login, count := range hours {
			total := count * anHour
			for _, offset := range []int{0, total / 2, total - limit} {
				listed, read, plans := reads.page(t, login, limit, offset, 2)
				page := apitest.DecodeBody[graph.PersonNodesForTest](t, listed)
				if listed.Code != http.StatusOK || page.Total != total || len(page.Rows) != limit {
					t.Fatalf("the list of %s from %d: status=%d total=%d rows=%d, want %d and %d", login, offset, listed.Code, page.Total, len(page.Rows), total, limit)
				}
				for table, most := range map[string]float64{
					"person_nodes":      limit + 2*anHour + 1,
					"person_node_hours": 2*float64(count+2*24) + 4,
					"comments":          2 * limit,
					"graph_tuples":      0,
				} {
					if read[table] > most {
						t.Errorf("%s, a page of %s's %d entries from %d visits %.0f rows of %s, want at most %.0f:\n%s", when, login, total, offset, read[table], table, most, plans)
					}
				}
				if read["person_nodes"] < limit {
					t.Errorf("%s, a page of %s's list visits %.0f rows of person_nodes, want its %d at least, so the count does not see what the page reads:\n%s", when, login, read["person_nodes"], limit, plans)
				}
			}
		}
	}
	reads.tieSessions(t, 0, sessions, 1, "short", "long")
	requireItsOwnHours("with one tie for each session")
	reads.hideTheProject(t)
	requireItsOwnHours("for a reader who may not read every project")
	reads.tieSessions(t, 0, sessions, repeats-1, "short", "long")
	requireItsOwnHours("with forty ties for each session")
	reads.requireTheCountSeesATie(t, "long")
}

// TestAPersonPageThatIsRefusedReadsNoSession holds the 404 of a reader who may see none of what a
// person wrote or received to the projects of the person's list and to the few nodes that no list
// shows.
// A refusal that asked each session of the person took seconds, and nothing keeps a reader from
// asking again.
func TestAPersonPageThatIsRefusedReadsNoSession(t *testing.T) {
	t.Parallel()
	const days, anHour, sessions, more, unlisted = 4, 3, 20, 200, 5
	reads := newPersonPageReads(t, "shut")
	reads.hideTheProject(t)
	reads.deliverComments(t, "shut", reads.hidden, days*24, anHour, 0, sessions)
	reads.writeAsks(t, "shut", unlisted-1)
	apitest.SeedExec(t, reads.database, "the hidden issue, which the person wrote", insertTie+`
		values ('issue', $1, 'authored_by', 'person', 'shut', now(), '{"kind":"user","id":"shut"}', 0, true)`, reads.hidden)

	refused := func(when string) map[string]float64 {
		t.Helper()
		listed, read, plans := reads.page(t, "shut", 20, 0, 1)
		if listed.Code != http.StatusNotFound {
			t.Fatalf("%s, the page of a person whose every node is hidden answers %d %s, want 404", when, listed.Code, listed.Body.String())
		}
		for table, most := range map[string]float64{"graph_tuples": 0, "comments": 0, "person_nodes": 2 * unlisted, "person_node_hours": 2} {
			if read[table] > most {
				t.Errorf("%s, the refusal visits %.0f rows of %s, want at most %.0f:\n%s", when, read[table], table, most, plans)
			}
		}
		if read["person_nodes"] < unlisted {
			t.Errorf("%s, the refusal visits %.0f rows of person_nodes, want each of the %d that no list shows:\n%s", when, read["person_nodes"], unlisted, plans)
		}
		return read
	}
	reads.tieSessions(t, 0, sessions, 1, "shut")
	few := refused("with a few sessions")
	reads.deliverComments(t, "shut", reads.hidden, days*24, anHour, sessions, more)
	reads.tieSessions(t, sessions, more, 2, "shut")
	if many := refused("with eleven times the sessions"); !maps.Equal(many, few) {
		t.Errorf("the refusal reads %v with %d sessions and %v with %d, want the same", few, sessions, many, sessions+more)
	}
	reads.requireTheCountSeesATie(t, "shut")

	apitest.SeedExec(t, reads.database, "a node that the reader may open and no list shows", insertTie+`
		values ('issue', $1, 'authored_by', 'person', 'shut', now(), '{"kind":"user","id":"shut"}', 0, true)`, reads.open)
	if listed, _, _ := reads.page(t, "shut", 20, 0, 2); listed.Code != http.StatusOK {
		t.Errorf("the page of a person who wrote one node that the reader may open answers %d, want an empty 200", listed.Code)
	}
}
