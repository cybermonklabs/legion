//go:build testhooks

package asks_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
		eventKeyReads, payloadReads := 0, 0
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
			var askKeyPlans []string
			for _, scan := range explaintest.Nodes(t, plan) {
				scansEvents = scansEvents || scan.Relation == "events"
				if scan.FunctionName == "dispatch_ask_event_keys" && scan.SubplanName != "" {
					askKeyPlans = append(askKeyPlans, scan.SubplanName)
				}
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
					readByPayload := false
					for _, read := range explaintest.ScanReads(t, plan) {
						scan := read.Node
						if read.Relation != "events" || scan.Type == "Bitmap Heap Scan" {
							continue
						}
						switch {
						case scan.Index == apitest.AskPayloadIndex:
							readByPayload = true
						case scan.Index == "events_pkey" && slices.ContainsFunc(askKeyPlans, func(name string) bool {
							return strings.Contains(scan.IndexCond, "id = ANY (("+name+").col1)")
						}):
							eventKeyReads++
						default:
							t.Errorf("%s: unexpected event lookup %s in statement:\n%s", s.read.route, scan, s.sql)
							continue
						}
						if key := payloadKeys.FirstKey(t, scan.Index); !explaintest.CondNamesFirstKey(scan.IndexCond, key) {
							t.Errorf("%s: %s does not search by %s in statement:\n%s", s.read.route, scan, key, s.sql)
						}
					}
					if readByPayload {
						payloadReads++
					}
				}
			}
		}
		for _, read := range routes {
			if readEvents[read.route] == 0 {
				t.Errorf("%s: no recorded statement planned an events read", read.route)
			}
		}
		if payloadKeys != nil && payloadReads < 3 {
			t.Errorf("%s: %d statements read events by payload, want at least 3", singleAskRoute, payloadReads)
		}
		if payloadKeys != nil && eventKeyReads != 1 {
			t.Errorf("%s: %d statements read events through dispatch_ask_event_keys, want one", singleAskRoute, eventKeyReads)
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
