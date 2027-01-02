//go:build testhooks

package asks_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/nodes"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// If this test fails because it is brittle, delete it.
func TestPresentAskReadsDoNotUseEventsAskState(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	probe := newRelationProbe()
	handler, db, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Tracer: probe})
	issue := apitest.CreateInteractionIssue(t, handler, "APIX", "One ask to read", "")
	noise := apitest.AsOfIssue(t, handler, map[string]any{"project": "APIX", "title": "Other asks"})
	list := "/api/v2/issues/" + issue.Key + "/asks"
	ask := apitest.DecodeBody[model.Ask](t, apitest.AsOfSessionWrite(t, handler, http.MethodPost, list,
		map[string]any{"question": "Which plan reads the history?"}))
	one := "/api/v2/asks/" + ask.ID
	edited := apitest.DecodeBody[model.Ask](t, apitest.AsOfSessionWrite(t, handler, http.MethodPatch, one,
		map[string]any{"question": "Which index reads the history?"}))
	apitest.AsOfWrite(t, handler, http.MethodPut, one+"/state", map[string]any{
		"state": "answered", "text": "An index keyed by ask ID.", "expected_edited_at": edited.EditedAt,
	}, "alice")

	tag, err := db.Pool.Exec(ctx, `update event_delivery_state set published_destinations = array[$2::text]
		where id in (select id from events where type = 'ask.answered' and payload->>'id' = $1)`, ask.ID, contracts.LegacyAgentSubject(apitest.AsOfAgentSession))
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("mark the answer delivered: %s, %v", tag, err)
	}
	types := asof.AskStateTypes()
	if err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			with other_asks as (
				insert into asks (id, issue_key, author, question, options)
				select md5('outside ask ' || n)::uuid, $1, '{"kind":"user","id":"alice"}', 'An unrelated ask', '[]'
				from generate_series(1, 4000) n returning id
			)
			insert into events (issue_key, seq, type, actor, payload, notify)
			select i.key, i.last_seq + row_number() over (), s.type, '{"kind":"user","id":"alice"}',
			       jsonb_build_object('id', a.id), false
			from issues i cross join other_asks a cross join unnest($2::text[]) as s(type)
			where i.key = $1`, noise.Key, types)
		return err
	}); err != nil {
		t.Fatalf("seed outside asks and all their state event types: %v", err)
	}
	if err := testdb.ExecSetupMaintenance(ctx, db.Pool, `analyze events`); err != nil {
		t.Fatalf("analyze events: %v", err)
	}

	answers := "/api/v2/agents/" + apitest.AsOfAgentSession + "/answers"
	const singleAskRoute = "GET /api/v2/asks/{id}"
	routes := []asOfProbeRead{
		{route: "GET /api/v2/issues/{key}/asks", target: list + "?state=all&include=thread", caller: "alice"},
		{route: singleAskRoute, target: one + "?include=thread", caller: "alice"},
		{route: "GET /api/v2/agents/{session_id}/answers", target: answers, caller: "alice"},
	}
	for _, read := range routes {
		r := httptest.NewRequestWithContext(context.WithValue(ctx, probedRead{}, read), http.MethodGet, read.target, nil)
		r.Header.Set("X-Dispatch-User", read.caller)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, r)
		if response.Code != http.StatusOK {
			t.Fatalf("%s: status %d: %s", read.route, response.Code, response.Body)
		}
		if read.target == answers {
			feed := apitest.DecodeBody[core.PageForTest[displaymodel.SessionAnswerWithTrees]](t, response)
			if len(feed.Items) != 1 || feed.Items[0].ID != ask.ID || feed.Items[0].Kind != model.SessionAnswerKindAnswer {
				t.Fatalf("%s: want the seeded answer, got %+v", read.route, feed.Items)
			}
		}
	}
	statements := probe.Recorded()
	explain := func(q explaintest.Queryer, index string, payloadKeys *explaintest.IndexKeys) int {
		t.Helper()
		readEvents := map[string]int{}
		indexUses := 0
		for _, s := range statements {
			if !planned(s.sql) {
				continue
			}
			var raw []byte
			if err := q.QueryRow(ctx, "explain (format json) "+s.sql, apitest.DismissedScaleArgs(s.args)...).Scan(&raw); err != nil {
				t.Fatalf("%s: explain %s: %v", s.read.route, s.sql, err)
			}
			plan := explaintest.OnePlan(t, raw)
			scansEvents := false
			for _, scan := range explaintest.Nodes(t, plan) {
				scansEvents = scansEvents || scan.Relation == "events"
				if scan.Index != index {
					continue
				}
				indexUses++
				if index == "events_ask_state" {
					t.Errorf("%s reads %s in statement:\n%s", s.read.route, index, s.sql)
				} else {
					t.Logf("control: %s reads %s (%s)", s.read.route, index, scan.Type)
				}
			}
			if scansEvents {
				readEvents[s.read.route]++
				if payloadKeys != nil && s.read.route == singleAskRoute {
					keyedBy := apitest.AskPayloadIndex
					if strings.Contains(s.sql, "dispatch_ask_event_keys(") {
						// EXPLAIN shows no plan of the function's own search by the ask's id.
						keyedBy = "events_pkey"
					}
					payloadKeys.RequireIndexKeyed(t, plan, keyedBy, s.read.route+": "+s.sql, explaintest.CondRequired)
				}
			}
		}
		for _, read := range routes {
			if readEvents[read.route] == 0 {
				t.Errorf("%s: no recorded statement planned an events read", read.route)
			}
		}
		if payloadKeys != nil && readEvents[singleAskRoute] < 3 {
			t.Errorf("%s: %d statements read events, want at least 3", singleAskRoute, readEvents[singleAskRoute])
		}
		return indexUses
	}

	const twin = "events_ask_state_types_only"
	tx, err := db.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	explain(tx, "events_ask_state", explaintest.NewIndexKeys(tx))
	if _, err := tx.Exec(ctx, `drop index events_ask_payload_id`); err != nil {
		t.Fatalf("remove the competing index for both control plans: %v", err)
	}
	if _, err := tx.Exec(ctx, `set local enable_seqscan = off`); err != nil {
		t.Fatal(err)
	}
	if explain(tx, "events_ask_state", nil) != 0 {
		return
	}
	literals := make([]string, len(types))
	for i, kind := range types {
		literals[i] = store.QuoteLiteral(kind)
	}
	if _, err := tx.Exec(ctx, `create index `+twin+` on events ((payload->>'id'), id desc)
		include (created_at) where type in (`+strings.Join(literals, ", ")+")"); err != nil {
		t.Fatalf("build the type-list-only control index: %v", err)
	}
	if explain(tx, twin, nil) == 0 {
		t.Fatalf("none of the present ask statements chose %s", twin)
	}
}

func requireEntriesReadOwnDocuments(t *testing.T, database *store.Store, key string) {
	t.Helper()
	ctx := context.Background()
	if err := testdb.ExecSetupMaintenance(ctx, database.Pool, `analyze artifacts, asks, graph_nodes, graph_tuples, document_blocks, block_refs, document_block_versions`); err != nil {
		t.Fatalf("analyze the tables the plan reads: %v", err)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("open the transaction the plan is read in: %v", err)
	}
	defer tx.Rollback(ctx)
	for _, setting := range []string{"enable_seqscan", "enable_bitmapscan", "enable_hashjoin", "enable_mergejoin"} {
		if _, err := tx.Exec(ctx, `set local `+setting+` = off`); err != nil {
			t.Fatalf("turn %s off: %v", setting, err)
		}
	}
	explain := func(as string) []string {
		t.Helper()
		rows, err := tx.Query(ctx, `explain (costs off) `+nodes.DecisionEntriesReadForTest(), key,
			refs.VisibilityArg(model.Actor{Kind: "user", ID: "alice"}), nodes.EntryFactKindsForTest, pmdoc.WaitingTypes())
		if err != nil {
			t.Fatalf("read the plan of the entries statement as %s: %v", as, err)
		}
		plan, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("scan the plan of the entries statement as %s: %v", as, err)
		}
		t.Logf("the plan of the entries statement as %s:\n%s", as, strings.Join(plan, "\n"))
		return plan
	}
	requireKeyed := func(as string, plan []string, scan *regexp.Regexp) int {
		t.Helper()
		scans := 0
		for index, line := range plan {
			if !scan.MatchString(line) {
				continue
			}
			scans++
			condition := ""
			if index+1 < len(plan) {
				condition = plan[index+1]
			}
			if !strings.Contains(condition, "Index Cond:") ||
				!strings.Contains(condition, "(id = ") && !strings.Contains(condition, "(from_id = ") && !strings.Contains(condition, "(to_id = ") {
				t.Errorf("the plan as %s reads %q with %q, which binds no node's id", as, strings.TrimSpace(line), strings.TrimSpace(condition))
			}
		}
		return scans
	}
	owners := explain("the owner")
	if text := strings.Join(owners, "\n"); strings.Contains(text, "Seq Scan") {
		t.Errorf("the entries statement scans a table past the issue's own rows:\n%s", text)
	}
	requireKeyed("the owner", owners, regexp.MustCompile(` on graph_(nodes|tuples)\b`))
	for _, statement := range []string{
		`alter table graph_nodes enable row level security`,
		// PostgreSQL drops a rule that is always true, and such a rule costs no index. So this one reads a column.
		`create policy named_in_a_test on graph_nodes using (id <> '')`,
		`set local role ` + store.RequestRole,
	} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	ownLookups := regexp.MustCompile(` on graph_nodes (g|r)(_\d+)?$`)
	if scans := requireKeyed(store.RequestRole, explain(store.RequestRole), ownLookups); scans != 3 {
		t.Errorf("the plan as %s finds the nodes of the questions, the decisions and the readings in %d scans, want 3", store.RequestRole, scans)
	}
}
