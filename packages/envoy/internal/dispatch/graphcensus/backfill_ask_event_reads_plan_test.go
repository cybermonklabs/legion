package graphcensus

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// askPlanFiller is how many events of dispatch-seed's filler types seedAskEventPlan writes before
// any event of an ask, as the seed writes its 841,064 filler events before its asks' opening events
// and its answers after them.
const askPlanFiller = 20000

// askPayloadIndex is the index each ask's events are read through: events_ask_payload_id
// (migration 0030), keyed by payload->>'id' over the four ask types.
const askPayloadIndex = "events_ask_payload_id"

// askRowsReadAsItStood is askRowsRead as it stood before it read each ask's events in one
// aggregate: a scalar subquery for its first ask.opened and another for its newest event of the
// three types, each ordered by id with a limit, which the planner may answer by walking
// events_pkey from either end until the ask's first match. The test holds askRowsRead to
// answering, for every ask, the events this answers.
var askRowsReadAsItStood = `
	select k.id::text, k.author, k.created_at, k.state, k.answer, k.resolution,
	       coalesce(anchor.ref_key, ''), coalesce(owner.ref_key, ''), coalesce(document.ref_key, ''),
	       coalesce((select e.id from events e
	                 where e.payload->>'id' = k.id::text and e.type = 'ask.opened'
	                 order by e.id limit 1), $2),
	       coalesce((select e.id from events e
	                 where e.payload->>'id' = k.id::text and e.type in ('ask.opened', 'ask.answered', 'ask.resolved')
	                 order by e.id desc limit 1), $2)` + askRowsOwed + `
	  and k.id = any($1::uuid[])
	order by k.id`

// askPlanStatistics states, over seedAskEventPlan's events, statistics of the events of
// dispatch-seed's database at scale 0.6729, over which a first boot's asks pass ran, from the
// counts its seed report gives: 902,967 events, of which 841,064 are its five filler types in
// equal shares, 53,828 an ask.opened, and 1,858 a comment.created, 1,616 an ask.answered, 1,614 an
// ask.resolved, 1,531 a message.answered and 1,456 a message.created, its deliveries; so
// events_ask_payload_id holds 57,058. The planner reads a relation's rows as its reltuples over
// its relpages times the pages it holds on disk, so each relpages is the pages the seed takes, as
// asof's postEditStatistics states them. The planner holds no statistics of payload->>'id' for a
// partial index and takes 0.5% of each type's events to match it, so on those counts it expects
// about 270 ask.opened events of one ask, where the seed's own would give it one, and prices every
// other way to read them against that.
var askPlanStatistics = []string{`
	select pg_restore_relation_stats('schemaname', 'public', 'relname', 'events',
	       'relpages', greatest(pg_relation_size('public.events') / current_setting('block_size')::bigint, 1)::integer,
	       'reltuples', 902967::real, 'relallvisible', 0::integer)`, `
	select pg_restore_relation_stats('schemaname', 'public', 'relname', 'events_pkey',
	       'relpages', greatest(pg_relation_size('public.events_pkey') / current_setting('block_size')::bigint, 2)::integer,
	       'reltuples', 902967::real, 'relallvisible', 0::integer)`, `
	select pg_restore_relation_stats('schemaname', 'public', 'relname', 'events_ask_payload_id',
	       'relpages', greatest(pg_relation_size('public.events_ask_payload_id') / current_setting('block_size')::bigint, 2)::integer,
	       'reltuples', 57058::real, 'relallvisible', 0::integer)`, `
	select pg_restore_attribute_stats('schemaname', 'public', 'relname', 'events', 'attname', 'type', 'inherited', false,
	       'null_frac', 0::real, 'avg_width', 13::integer, 'n_distinct', 12::real,
	       'most_common_vals', '{child.added,child.status,comment.resolved,message.accepted,artifact.version.created,ask.opened,comment.created,ask.answered,ask.resolved,message.answered,message.created}'::text,
	       'most_common_freqs', '{0.1862,0.1862,0.1862,0.1862,0.1862,0.0596,0.0021,0.0018,0.0018,0.0017,0.0016}'::real[])`,
}

// TestTheAskBatchReadsEachAsksEventsByOneProbe holds the asks pass's read of a batch under its
// locks (askRowsRead) to reading the events of each ask of the batch by one probe of
// events_ask_payload_id, keyed by the ask, whatever the size of the event log before them, and to
// answering for each ask the ask.opened that recorded it and the newest event that wrote its
// answer state. As it stood, two subqueries ordered by id with a limit, it was planned over a
// seeded copy of 427,625 events, whose last 27,625 were the asks', as a walk of events_pkey to
// each ask's first match: each ask of a batch read 413,122 events for its ask.opened and 13,183
// for its answer, 12.5 s for a batch of 200 asks. That plan needs a log that large to be chosen,
// so this test holds the read's own shape, which leaves no walk to choose.
//
// The seed is one batch of asks naming no node (backfillBatch), after askPlanFiller filler events:
// one with no event, one answered with no ask.opened, and the others opened, some then answered,
// answered and resolved, opened again, or edited and named by a comment.created, neither of which
// writes an answer state. The read must answer, for every ask, the lowest id of its ask.opened and
// the highest of its three answer-state types, as the seed recorded them, the store's sentinel
// where it has none, and the read as it stood must answer the same. Then, on the seeded database's
// statistics (askPlanStatistics), with hash and merge joins off and under each plan-cache mode,
// every read of events in the analyzed plan must be a probe of events_ask_payload_id by its first
// key, run once for each ask of the batch, that examines no event but the batch's own of the
// index's types (relationReads): no walk of events, no read of it whole, and no bitmap AND with an
// index read whole. The control is the same read with events_ask_payload_id dropped inside the
// explaining transaction, as a database without the index stands: it must plan, run, and fail the
// check under both modes with a read of events that ran.
func TestTheAskBatchReadsEachAsksEventsByOneProbe(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	pool := database.Pool
	wantOpened, wantSettled, indexed := seedAskEventPlan(t, database)

	batch, err := readAskBatch(ctx, database, askBatchRead, zeroUUID, backfillBatch)
	if err != nil {
		t.Fatalf("read the first ask batch: %v", err)
	}
	ids := make([]string, len(batch))
	for index, row := range batch {
		ids[index] = row.askID
	}
	for _, read := range []struct{ name, sql string }{
		{"the ask batch", askRowsRead},
		{"the ask batch as it stood", askRowsReadAsItStood},
	} {
		opened, settled := askBatchEvents(t, pool, read.sql, ids)
		requireSameEvents(t, read.name+"'s ask.opened", opened, wantOpened, backfillBatch)
		requireSameEvents(t, read.name+"'s newest answer-state event", settled, wantSettled, backfillBatch)
	}

	for _, statistic := range askPlanStatistics {
		if _, err := pool.Exec(ctx, statistic); err != nil {
			t.Fatalf("state the seeded database's statistics of events: %v\n%s", err, statistic)
		}
	}
	keys := explaintest.NewIndexKeys(pool)
	read := explaintest.Statement{SQL: askRowsRead, Args: []any{ids, graphstore.NoEvent}}
	dropped := []explaintest.Statement{{SQL: "drop index " + askPayloadIndex}}
	// Every transaction a plan is read in runs under the shared wait's bound: the control's drop
	// index waits for every lock on events, and one held for ever fails it there.
	waitCtx := testwait.Context(t)
	for _, mode := range explaintest.PlanCacheModes {
		plan := explaintest.ExplainAfter(t, waitCtx, pool, nil, read, mode, "json")
		reads := relationReads(t, keys, plan, "events", askPayloadIndex)
		examined := eventsExamined(t, plan)
		switch {
		case len(reads.unprobed) > 0:
			t.Errorf("the ask batch under %s reads events other than by a probe of %s:\n  %s\nplan:\n%s", mode, askPayloadIndex,
				strings.Join(reads.unprobed, "\n  "), explaintest.ExplainAfter(t, waitCtx, pool, nil, read, mode, "text"))
		case reads.probeLoops != backfillBatch:
			t.Errorf("the ask batch under %s probes %s %.0f time(s), want %d, once for each ask of its batch:\n  %s\nplan:\n%s",
				mode, askPayloadIndex, reads.probeLoops, backfillBatch, strings.Join(reads.probed, "\n  "),
				explaintest.ExplainAfter(t, waitCtx, pool, nil, read, mode, "text"))
		case examined > float64(indexed):
			t.Errorf("the ask batch under %s examines %.0f events, want at most %d, the batch's own of %s's types:\nplan:\n%s",
				mode, examined, indexed, askPayloadIndex, explaintest.ExplainAfter(t, waitCtx, pool, nil, read, mode, "text"))
		default:
			t.Logf("the ask batch under %s examines %.0f events:\n  %s", mode, examined, strings.Join(reads.probed, "\n  "))
		}

		control := explaintest.ExplainAfter(t, waitCtx, pool, dropped, read, mode, "json")
		without := relationReads(t, keys, control, "events", askPayloadIndex)
		if len(without.unprobed) == 0 || without.unprobedLoops == 0 {
			t.Errorf("the ask batch with %s dropped, the control, reads events by no other way that ran under %s, so the check cannot tell a read of events whole from a probe:\n%s",
				askPayloadIndex, mode, explaintest.ExplainAfter(t, waitCtx, pool, dropped, read, mode, "text"))
			continue
		}
		t.Logf("the ask batch with %s dropped under %s examines %.0f events and fails the check, as the control must:\n  %s",
			askPayloadIndex, mode, eventsExamined(t, control), strings.Join(without.unprobed, "\n  "))
	}
}

// eventsExamined is how many events every read of events in plan, one "Plan" node of EXPLAIN
// (ANALYZE, FORMAT JSON), fetched over every time it ran: the rows each answered and those its
// filter and its index recheck removed.
func eventsExamined(t *testing.T, plan []byte) float64 {
	t.Helper()
	var examined float64
	for _, node := range explaintest.Nodes(t, plan) {
		if node.Relation == "events" {
			examined += (node.Rows + node.RowsRemovedByFilter + node.RowsRemovedByIndexRecheck) * node.Loops
		}
	}
	return examined
}

// askBatchEvents runs read, askRowsRead or a statement of its columns, over the batch ids, and
// answers the two events it gave each ask: its ask.opened and its newest answer-state event.
func askBatchEvents(t *testing.T, pool *store.Pool, read string, ids []string) (opened, settled map[string]int64) {
	t.Helper()
	rows, err := pool.Query(context.Background(), `
		select id, opened, settled
		from (`+read+`) as batch (id, author, created_at, state, answer, resolution, anchor, owner, document, opened, settled)
	`, ids, graphstore.NoEvent)
	if err != nil {
		t.Fatalf("read the ask batch: %v", err)
	}
	opened, settled = map[string]int64{}, map[string]int64{}
	for rows.Next() {
		var id string
		var first, newest int64
		if err := rows.Scan(&id, &first, &newest); err != nil {
			t.Fatalf("read an ask of the batch: %v", err)
		}
		opened[id], settled[id] = first, newest
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the ask batch: %v", err)
	}
	return opened, settled
}

// seedAskEventPlan writes the seed TestTheAskBatchReadsEachAsksEventsByOneProbe reads: project BAE,
// its issue BAE-1, askPlanFiller events of dispatch-seed's filler types on it, then backfillBatch
// asks on it naming no node, their nodes (backfillObjectNodes, which the asks pass follows), and
// their events in stages, each after the last. It analyzes the tables the read plans over, with
// autovacuum off for events so the statistics the test states stay. It answers, for every ask, the
// lowest id of its ask.opened and the highest of its events of the three answer-state types, read
// off what each insert returned, graphstore.NoEvent where it has none; and how many events of the
// asks the index holds.
func seedAskEventPlan(t *testing.T, database *store.Store) (opened, settled map[string]int64, indexed int) {
	t.Helper()
	ctx := context.Background()
	pool := database.Pool
	for _, step := range []struct {
		what, sql string
		args      []any
	}{
		{"seed project BAE", `insert into projects (key, name, default_assignee) values ('BAE', 'Backfill ask events', 'alice')`, nil},
		{"seed issue BAE-1", `
			insert into issues (key, project_key, number, title, created_by, rank)
			values ('BAE-1', 'BAE', 1, 'Asks', '{"kind":"user","id":"alice"}', 'U')`, nil},
		{"record the filler events", `
			insert into events (issue_key, seq, type, actor, payload, notify)
			select 'BAE-1', i,
			       (array['child.added', 'child.status', 'comment.resolved', 'message.accepted', 'artifact.version.created'])[1 + i % 5],
			       '{"kind":"user","id":"alice"}', '{"seeded":true}'::jsonb, false
			from generate_series(1, $1::int) i`, []any{askPlanFiller}},
		{"write the asks naming no node", `
			insert into asks (issue_key, author, question, created_at)
			select 'BAE-1', '{"kind":"user","id":"alice"}', 'Ship ' || i || '?', now() - interval '1 day' + i * interval '1 second'
			from generate_series(1, $1::int) i`, []any{backfillBatch}},
	} {
		if _, err := pool.Exec(ctx, step.sql, step.args...); err != nil {
			t.Fatalf("%s: %v", step.what, err)
		}
	}
	if _, err := backfillObjectNodes(ctx, database); err != nil {
		t.Fatalf("write the nodes of the seeded issue and asks: %v", err)
	}
	opened, settled = map[string]int64{}, map[string]int64{}
	rows, err := pool.Query(ctx, `select id::text from asks where issue_key = 'BAE-1'`)
	if err != nil {
		t.Fatalf("read the seeded asks: %v", err)
	}
	asks, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(asks) != backfillBatch {
		t.Fatalf("read %d seeded asks (%v), want %d", len(asks), err, backfillBatch)
	}
	for _, ask := range asks {
		opened[ask], settled[ask] = graphstore.NoEvent, graphstore.NoEvent
	}
	// Each stage writes one type for the asks whose place in the order of their creation (n)
	// matches its condition: the first ask has no event, the second an ask.answered alone, and of
	// the rest, by n % 5, 1 is answered, 2 answered and resolved, 3 opened again, and 4 edited and
	// named by a comment.created.
	for _, stage := range []struct{ eventType, which string }{
		{"ask.opened", "n >= 2"},
		{"ask.edited", "n >= 2 and n % 5 = 4"},
		{"comment.created", "n >= 2 and n % 5 = 4"},
		{"ask.answered", "n = 1 or (n >= 2 and n % 5 in (1, 2))"},
		{"ask.resolved", "n >= 2 and n % 5 = 2"},
		{"ask.opened", "n >= 2 and n % 5 = 3"},
	} {
		rows, err := pool.Query(ctx, `
			insert into events (issue_key, seq, type, actor, payload, notify)
			select 'BAE-1', (select max(seq) from events where issue_key = 'BAE-1') + row_number() over (order by k.n),
			       $1, '{"kind":"user","id":"alice"}', jsonb_build_object('id', k.id::text), false
			from (select id, row_number() over (order by created_at, id) - 1 as n from asks where issue_key = 'BAE-1') k
			where `+stage.which+`
			returning payload->>'id', id`, stage.eventType)
		if err != nil {
			t.Fatalf("record the %s events: %v", stage.eventType, err)
		}
		for rows.Next() {
			var ask string
			var id int64
			if err := rows.Scan(&ask, &id); err != nil {
				t.Fatalf("read a recorded %s event: %v", stage.eventType, err)
			}
			switch stage.eventType {
			case "ask.opened":
				if opened[ask] == graphstore.NoEvent || id < opened[ask] {
					opened[ask] = id
				}
				fallthrough
			case "ask.answered", "ask.resolved":
				settled[ask] = max(settled[ask], id)
			}
			if stage.eventType != "comment.created" {
				indexed++
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("record the %s events: %v", stage.eventType, err)
		}
	}
	for _, step := range []string{
		`alter table events set (autovacuum_enabled = false)`,
		`analyze events, asks, issues, artifacts, graph_nodes`,
	} {
		if _, err := pool.Exec(ctx, step); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
	}
	return opened, settled, indexed
}
