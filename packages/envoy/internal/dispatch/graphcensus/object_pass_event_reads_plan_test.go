package graphcensus

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The seed of TestTheObjectPassReadsEachCreateEventThroughItsIndex: createPlanIssues issues, each
// with createPlanSentinelDocs documents a removal can take, whose node's one state statement
// stands at the sentinel and which have no artifact.created event, and createPlanNewDocs documents
// with no node, each with the artifact.created event that made it; and createPlanFiller
// message.created events, spread over the issues. The documents fit in one batch (backfillBatch),
// so the first batch reaches every one of them, and the filler makes a read of an issue's events
// cost the planner more than a probe of an index's key, as an issue's many events do on any
// deployment.
const (
	createPlanIssues       = 20
	createPlanSentinelDocs = 3
	createPlanNewDocs      = 2
	createPlanFiller       = 4000
)

// createEventIndex is the index each read of a document's create event probes (migration
// 20261206200000).
const createEventIndex = "events_artifact_created"

// TestTheObjectPassReadsEachCreateEventThroughItsIndex holds the object pass's read of the
// documents their marker does not mark (the artifact read of objectKinds, which readObjectNodes
// runs for WriteOwedObjectNodes and AsksOwed) to reading each document's create event through a
// probe of events_artifact_created (migration 20261206200000): noCreateEvent in ownLiveStatement,
// for each document a removal can take whose node's newest state statement stands at the
// sentinel, and ownCreateEvent, for each document the read answers. Without that index each such
// read reads every event of the document's issue, once per document on each pass.
//
// The seed is read first, and the read must answer each document with no node with the event that
// made it, and no document whose node stands at the sentinel, so the plans below are of a read
// that finds its events. Then, with hash and merge joins off and under each plan-cache mode, the
// read is explained from its start, as readObjectNodes runs it, and every read of events in the
// analyzed plan that looks for a create event (readsACreateEvent) must be a probe of
// events_artifact_created by its first key, run once for each document the read reaches
// (relationReadsWhere). The plan's two other reads of events look for no create event by the
// document, and are not judged: the probe of events_pkey by the source event of the node's state
// statement (ownLiveStatement), and a project's document's read of its own events through
// events_artifact_id_seq_key (ownCreateEvent), which the seed never runs. The control is the same
// read with events_artifact_created dropped inside the explaining transaction, as the database
// stood before its migration: it must plan, run, and fail the check under both modes with a read
// of events that ran.
func TestTheObjectPassReadsEachCreateEventThroughItsIndex(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	pool := database.Pool
	seedCreatePlan(t, pool)

	kind := objectKindOf(t, graphstore.KindArtifact)
	wantEvents := eventsByKey(t, pool, `
		select a.ref_key, e.id
		from artifacts a
		join events e on e.type = 'artifact.created' and e.payload->'artifact'->>'id' = a.id::text
		where a.project_key = 'OPC'`)
	nodes, err := readObjectNodes(ctx, database, kind.kind, kind.read, kind.start, backfillBatch)
	if err != nil {
		t.Fatalf("read the first document batch: %v", err)
	}
	gotEvents := map[string]int64{}
	for _, node := range nodes {
		gotEvents[node.ID] = node.SourceEvent
	}
	requireSameEvents(t, "the document batch", gotEvents, wantEvents, createPlanIssues*createPlanNewDocs)

	keys := explaintest.NewIndexKeys(pool)
	statement := explaintest.Statement{SQL: kind.read, Args: []any{kind.start, backfillBatch}}
	probes := float64(createPlanIssues * (createPlanSentinelDocs + createPlanNewDocs))
	dropped := []explaintest.Statement{{SQL: "drop index if exists " + createEventIndex}}
	// Every transaction a plan is read in runs under the shared wait's bound: the control's drop
	// index waits for every lock on events, and one held for ever fails it there.
	ctx = testwait.Context(t)
	for _, mode := range explaintest.PlanCacheModes {
		judged := func(node explaintest.Node) bool {
			if !readsACreateEvent(node) {
				return false
			}
			if node.Loops < 1 {
				t.Errorf("the document batch under %s holds a create-event read that never ran: %s", mode, node)
			}
			return true
		}
		plan := explaintest.ExplainAfter(t, ctx, pool, nil, statement, mode, "json")
		reads := relationReadsWhere(t, keys, plan, "events", createEventIndex, judged)
		switch {
		case len(reads.unprobed) > 0:
			t.Errorf("the document batch under %s reads a create event other than by a probe of %s:\n  %s\nplan:\n%s", mode, createEventIndex,
				strings.Join(reads.unprobed, "\n  "), explaintest.ExplainAfter(t, ctx, pool, nil, statement, mode, "text"))
		case reads.probeLoops != probes:
			t.Errorf("the document batch under %s probes %s %.0f time(s), want %.0f, once for each document it reaches:\n  %s\nplan:\n%s",
				mode, createEventIndex, reads.probeLoops, probes, strings.Join(reads.probed, "\n  "),
				explaintest.ExplainAfter(t, ctx, pool, nil, statement, mode, "text"))
		default:
			t.Logf("the document batch under %s:\n  %s", mode, strings.Join(reads.probed, "\n  "))
		}

		control := relationReadsWhere(t, keys, explaintest.ExplainAfter(t, ctx, pool, dropped, statement, mode, "json"), "events", createEventIndex, judged)
		if len(control.unprobed) == 0 || control.unprobedLoops != probes {
			t.Errorf("the document batch with %s dropped, the control, ran %.0f unprobed create-event read(s) under %s, want %.0f, once for each document, so the check cannot tell a read of an issue's events from a probe:\n%s",
				createEventIndex, control.unprobedLoops, mode, probes, explaintest.ExplainAfter(t, ctx, pool, dropped, statement, mode, "text"))
		} else {
			t.Logf("the document batch with %s dropped under %s fails the check, as the control must:\n  %s", createEventIndex, mode, strings.Join(control.unprobed, "\n  "))
		}
	}
}

// createEventCond is how a plan prints a comparison of an event's payload->'artifact'->>'id' with
// a value, whether a node tests it as its index condition, its recheck or its filter.
const createEventCond = "((payload -> 'artifact'::text) ->> 'id'::text) = "

// readsACreateEvent is whether node, a read of events, looks for a document's create event: one of
// its conditions compares the event's payload->'artifact'->>'id' with the document's id, as
// noCreateEvent and ownCreateEvent do. The probe of events_pkey by a state statement's source
// event tests that expression for null alone, and a project's document's read keys its own events
// by artifact_id, so neither is one.
func readsACreateEvent(node explaintest.Node) bool {
	return strings.Contains(node.IndexCond+" "+node.RecheckCond+" "+node.Filter, createEventCond)
}

// seedCreatePlan writes the seed TestTheObjectPassReadsEachCreateEventThroughItsIndex reads (the
// constants above say what it holds) and analyzes the tables its read plans over.
func seedCreatePlan(t *testing.T, pool *store.Pool) {
	t.Helper()
	ctx := context.Background()
	for _, step := range []struct {
		what, sql string
		args      []any
	}{{
		what: "seed project OPC",
		sql:  `insert into projects (key, name, default_assignee) values ('OPC', 'Object pass creates', 'alice')`,
	}, {
		what: "seed the issues",
		sql: `insert into issues (key, project_key, number, title, created_by, rank)
			select 'OPC-' || i, 'OPC', i, 'Issue ' || i, '{"kind":"user","id":"alice"}', 'U'
			from generate_series(1, $1::int) i`,
		args: []any{createPlanIssues},
	}, {
		what: "seed each issue's documents whose node stands at the sentinel",
		sql: `insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
			select i.key, 'OPC', 'sentinel-' || k, 'sentinel-' || k || '.md', 'doc', false, '{"kind":"user","id":"alice"}'
			from issues i cross join generate_series(1, $1::int) k
			where i.project_key = 'OPC'`,
		args: []any{createPlanSentinelDocs},
	}, {
		what: "seed each issue's documents with no node",
		sql: `insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
			select i.key, 'OPC', 'new-' || k, 'new-' || k || '.md', 'doc', false, '{"kind":"user","id":"alice"}'
			from issues i cross join generate_series(1, $1::int) k
			where i.project_key = 'OPC'`,
		args: []any{createPlanNewDocs},
	}, {
		what: "write the nodes of the documents that stand at the sentinel",
		sql: `insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key)
			select 'artifact', a.ref_key, 'document', 'project', 'live', '{}'::jsonb, now(), '{"kind":"system","id":"create-plan"}'::jsonb, 0, 'OPC'
			from artifacts a where a.project_key = 'OPC' and a.slug like 'sentinel-%'`,
	}, {
		what: "state each of those nodes live at the sentinel",
		sql: `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			select 'artifact', a.ref_key, 'state', 'value', 'live', now(), '{"kind":"system","id":"create-plan"}'::jsonb, 0
			from artifacts a where a.project_key = 'OPC' and a.slug like 'sentinel-%'`,
	}, {
		what: "record the artifact.created event of each document with no node",
		sql: `insert into events (issue_key, seq, type, actor, payload, notify)
			select a.issue_key, row_number() over (partition by a.issue_key order by a.slug), 'artifact.created', '{"kind":"user","id":"alice"}',
			       jsonb_build_object('artifact', jsonb_build_object('id', a.id::text)), false
			from artifacts a where a.project_key = 'OPC' and a.slug like 'new-%'`,
	}, {
		what: "record the filler events",
		sql: `insert into events (issue_key, seq, type, actor, payload, notify)
			select 'OPC-' || (1 + i % $2::int), 1000 + i, 'message.created', '{"kind":"user","id":"alice"}', jsonb_build_object('n', i), false
			from generate_series(1, $1::int) i`,
		args: []any{createPlanFiller, createPlanIssues},
	}, {
		what: "analyze the seeded tables",
		sql:  `analyze events, artifacts, artifact_retirements, issues, graph_nodes, graph_tuples`,
	}} {
		if _, err := pool.Exec(ctx, step.sql, step.args...); err != nil {
			t.Fatalf("%s: %v", step.what, err)
		}
	}
}
