package graphcensus

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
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

// createEventIndex is the index that keys each document's create event (migration
// 20261206200000), which the control drops.
const createEventIndex = "events_artifact_created"

// ownerActivityIndex is the index of an issue's events by time (migration 20261120140002), whose
// predicate an `artifact.created` type implies: a read of a document's create event through it
// reads every event of the document's issue, which is what an object pass read without
// events_artifact_created did, more than 60 s for two of its statements at production-10x.
const ownerActivityIndex = "events_issue_activity"

// TestTheObjectPassReadsEachCreateEventThroughItsIndex holds the object pass's statements that
// read a document's create event to reading none of them through events_issue_activity: the read
// of the queued documents their marker does not mark (the artifact read of objectKinds, which
// readObjectNodes runs for WriteOwedObjectNodes and AsksOwed), in noCreateEvent of
// ownLiveStatement, for each document a removal can take whose node's newest state statement
// stands at the sentinel, and in ownCreateEvent, for each document the read answers; and the
// clear of the queued documents that owe nothing (objectKind.clear), in the same noCreateEvent.
// Any other read of a create event passes - a probe of events_artifact_created (migration
// 20261206200000) by the document's id, and a bitmap of that index and-ed with the issue's
// events_issue_key_seq_key, which the planner took at production-10x - since each keys the one
// event by the document. Through events_issue_activity each read reads every event of the
// document's issue, once per document on each pass.
//
// The seed is read first, and the read must answer each document with no node with the event that
// made it, and no document whose node stands at the sentinel, so the plans below are of a read
// that finds its events. Then, with hash and merge joins off and under each plan-cache mode, each
// statement is explained from its start, as the pass runs it, and every read of events in the
// analyzed plan that looks for a create event (readsACreateEvent) must read through another
// index than events_issue_activity, and run: the document read's once for each document it
// reaches, the clear's at least once. The plan's two other reads of events look for no create
// event by the document, and are not judged: the probe of events_pkey by the source event of the
// node's state statement (ownLiveStatement), and a project's document's read of its own events
// through events_artifact_id_seq_key (ownCreateEvent), which the seed never runs. The control is
// the same statement with events_artifact_created dropped inside the explaining transaction, as
// the database stood before its migration: it must plan, run, and fail the check under both modes
// with a read of a create event through events_issue_activity that ran.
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

	dropped := []explaintest.Statement{{SQL: "drop index if exists " + createEventIndex}}
	// Every transaction a plan is read in runs under the shared wait's bound: the control's drop
	// index waits for every lock on events, and one held for ever fails it there.
	ctx = testwait.Context(t)
	for _, read := range []struct {
		name      string
		statement explaintest.Statement
		// loops is how many times the statement's create-event reads run in all, 0 where it is
		// any number above 0.
		loops float64
	}{
		{"the document batch", explaintest.Statement{SQL: kind.read, Args: []any{kind.start, backfillBatch}},
			float64(createPlanIssues * (createPlanSentinelDocs + createPlanNewDocs))},
		{"the document clear", explaintest.Statement{SQL: kind.clear, Args: []any{kind.start, backfillBatch}}, 0},
	} {
		for _, mode := range explaintest.PlanCacheModes {
			reads := createEventReads(t, explaintest.ExplainAfter(t, ctx, pool, nil, read.statement, mode, "json"))
			switch {
			case len(reads.through) > 0:
				t.Errorf("%s under %s reads a create event through %s:\n  %s\nplan:\n%s", read.name, mode, ownerActivityIndex,
					strings.Join(reads.through, "\n  "), explaintest.ExplainAfter(t, ctx, pool, nil, read.statement, mode, "text"))
			case reads.otherLoops == 0 || read.loops > 0 && reads.otherLoops != read.loops:
				t.Errorf("%s under %s runs its create-event reads %.0f time(s), want %s:\n  %s\nplan:\n%s",
					read.name, mode, reads.otherLoops, wantLoops(read.loops), strings.Join(reads.other, "\n  "),
					explaintest.ExplainAfter(t, ctx, pool, nil, read.statement, mode, "text"))
			default:
				t.Logf("%s under %s:\n  %s", read.name, mode, strings.Join(reads.other, "\n  "))
			}

			control := createEventReads(t, explaintest.ExplainAfter(t, ctx, pool, dropped, read.statement, mode, "json"))
			if control.throughLoops == 0 || read.loops > 0 && control.throughLoops != read.loops {
				t.Errorf("%s with %s dropped, the control, ran %.0f create-event read(s) through %s under %s, want %s, so the check cannot tell a read of an issue's events from a read of the document's:\n%s",
					read.name, createEventIndex, control.throughLoops, ownerActivityIndex, mode, wantLoops(read.loops),
					explaintest.ExplainAfter(t, ctx, pool, dropped, read.statement, mode, "text"))
			} else {
				t.Logf("%s with %s dropped under %s fails the check, as the control must:\n  %s", read.name, createEventIndex, mode,
					strings.Join(control.through, "\n  "))
			}
		}
	}
}

// wantLoops says how many times a statement's create-event reads must run: loops, once for each
// document the read reaches, or at least once where loops is 0.
func wantLoops(loops float64) string {
	if loops == 0 {
		return "at least once"
	}
	return fmt.Sprintf("%.0f, once for each document it reaches", loops)
}

// eventReads is what createEventReads found of a plan's reads of a document's create event: each
// read through events_issue_activity (through) and each other read (other), as a failure or a log
// names it, and how many times the reads of each ran in all.
type eventReads struct {
	through, other           []string
	throughLoops, otherLoops float64
}

// createEventReads judges every node of plan, one "Plan" node of EXPLAIN (ANALYZE, FORMAT JSON),
// that reads events and looks for a document's create event (readsACreateEvent), as
// relationReadsWhere walks them: an index scan reads through its index, and a bitmap heap scan
// through every index of its bitmap (explaintest.BitmapHeapScans), so a BitmapAnd that holds
// events_issue_activity reads through it too. A read that names events_issue_activity among them
// is one through it; any other read passes, whatever other index it reads.
func createEventReads(t *testing.T, plan json.RawMessage) eventReads {
	t.Helper()
	var reads eventReads
	bitmaps := explaintest.BitmapHeapScans(t, plan, "events")
	for _, node := range explaintest.Nodes(t, plan) {
		if node.Relation != "events" {
			continue
		}
		read := fmt.Sprintf("%s ran %.0f time(s), %.0f row(s) each", node, node.Loops, node.Rows)
		indexes := []string{node.Index}
		if node.Type == "Bitmap Heap Scan" {
			scan := bitmaps[0]
			bitmaps = bitmaps[1:]
			indexes = indexes[:0]
			for _, index := range scan.BitmapIndexScans {
				indexes = append(indexes, index.Index)
			}
			read += " through " + scan.Bitmap.Type + " of " + strings.Join(indexes, ", ")
		}
		if !readsACreateEvent(node) {
			continue
		}
		if slices.Contains(indexes, ownerActivityIndex) {
			reads.through = append(reads.through, read+": a create event is read through "+ownerActivityIndex+", every event of the document's issue")
			reads.throughLoops += node.Loops
			continue
		}
		reads.other = append(reads.other, read)
		reads.otherLoops += node.Loops
	}
	return reads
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
