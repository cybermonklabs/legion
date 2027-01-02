package graphcensus

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The seed of TestTheCommentPassesEventReadsProbeTheirIndexes: eventPlanIssues issues;
// eventPlanComments comments on them naming no node, each with the comment.created event that
// stored it; eventPlanMovedPosts comments the copy carried from a message, naming no node, each
// with the message.created event of its message; and eventPlanFiller events of another type. The
// comments fit in one batch (commentBatch), so the first batch reaches every one of them, and the
// filler makes a read of events whole cost the planner more than a probe of an index's key, as it
// does on any deployment's events.
const (
	eventPlanIssues     = 20
	eventPlanComments   = 50
	eventPlanMovedPosts = 20
	eventPlanFiller     = 5000
)

type eventPlanRead struct {
	name      string
	probes    map[string]float64
	statement explaintest.Statement
}

// TestTheCommentPassesEventReadsProbeTheirIndexes holds the reads of events the comment pass makes for
// each batch to a probe of an index of their own: the read of the comment.created event of each of
// the batch's comments (CommentRowsStatement, through events_comment_created_id, migration
// 20261119020800) and of the message.created event of each moved post among them (through
// events_message_state, migration 20261120140004). Without them each such read is a read of events
// whole, once per comment of the run.
//
// The seed is read first, and the read must answer every comment it seeded with the event that
// recorded it, so the plans below are of reads that find their events. Then, with hash and merge
// joins off and under each plan-cache mode, every read of events in the analyzed plan must be a
// probe of one of the read's indexes by its first key, each run once for each row it reads an event
// for (relationReads). The control is the same read with each of those indexes dropped in turn
// inside the explaining transaction, as the database stood before its migration: it must plan, run,
// and fail the check under both modes with a read of events that ran.
func TestTheCommentPassesEventReadsProbeTheirIndexes(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	facts.LetRowsDiffer(t, database.Pool)
	pool := database.Pool
	seedEventPlan(t, pool)

	wantCommentEvents := eventsByKey(t, pool, `
		select payload->>'id', id from events where type in ('comment.created', 'message.created')`)
	commentIDs, causes, _, err := readCommentRows(ctx, database, "00000000-0000-0000-0000-000000000000")
	if err != nil {
		t.Fatalf("read the first comment batch: %v", err)
	}
	gotCommentEvents := map[string]int64{}
	for i, id := range commentIDs {
		gotCommentEvents[id] = causes[i]
	}
	requireSameEvents(t, "the comment batch", gotCommentEvents, wantCommentEvents, eventPlanComments+eventPlanMovedPosts)

	keys := explaintest.NewIndexKeys(pool)
	for _, read := range []eventPlanRead{{
		name: "the comment batch's read of each comment's comment.created event and each moved post's message.created event",
		probes: map[string]float64{
			"events_comment_created_id": eventPlanComments + eventPlanMovedPosts,
			"events_message_state":      eventPlanMovedPosts,
		},
		statement: explaintest.Statement{SQL: CommentRowsStatement, Args: []any{zeroUUID, commentBatch, graphstore.NoEvent}},
	}} {
		indexes := slices.Sorted(maps.Keys(read.probes))
		t.Run(strings.Join(indexes, ","), func(t *testing.T) {
			// Every transaction a plan is read in runs under the shared wait's bound: the control's
			// drop index waits for every lock on events, and one held for ever fails it there.
			ctx := testwait.Context(t)
			for _, mode := range explaintest.PlanCacheModes {
				plan := explaintest.ExplainAfter(t, ctx, pool, nil, read.statement, mode, "json")
				reads := relationReads(t, keys, plan, "events", indexes...)
				if len(reads.unprobed) > 0 {
					t.Errorf("%s under %s reads events other than by a probe of %s:\n  %s\nplan:\n%s", read.name, mode, indexes,
						strings.Join(reads.unprobed, "\n  "), explaintest.ExplainAfter(t, ctx, pool, nil, read.statement, mode, "text"))
				}
				for _, index := range indexes {
					if reads.probesOf[index] != read.probes[index] {
						t.Errorf("%s under %s probes %s %.0f time(s), want %.0f, once for each row it reads an event for:\n  %s\nplan:\n%s",
							read.name, mode, index, reads.probesOf[index], read.probes[index], strings.Join(reads.probed, "\n  "),
							explaintest.ExplainAfter(t, ctx, pool, nil, read.statement, mode, "text"))
					}
				}
				t.Logf("%s under %s:\n  %s", read.name, mode, strings.Join(reads.probed, "\n  "))

				for _, index := range indexes {
					dropped := []explaintest.Statement{{SQL: "drop index " + index}}
					control := relationReads(t, keys, explaintest.ExplainAfter(t, ctx, pool, dropped, read.statement, mode, "json"), "events", indexes...)
					if len(control.unprobed) == 0 || control.unprobedLoops == 0 {
						t.Errorf("%s with %s dropped, the control, reads events by no other way that ran under %s, so the check cannot tell a read of events whole from a probe:\n%s",
							read.name, index, mode, explaintest.ExplainAfter(t, ctx, pool, dropped, read.statement, mode, "text"))
					} else {
						t.Logf("%s with %s dropped under %s fails the check, as the control must:\n  %s", read.name, index, mode, strings.Join(control.unprobed, "\n  "))
					}
				}
			}
		})
	}
}

// planReads is what relationReads found of one relation's reads in a plan: each probe and each
// other read, as a failure or a log names it; how many times the probes and the other reads ran
// in all, and the probes of each index; and how many rows the reads answered in all, over every
// time each ran.
type planReads struct {
	probed, unprobed          []string
	probeLoops, unprobedLoops float64
	probesOf                  map[string]float64
	rows                      float64
}

// relationReads judges every node of plan, one "Plan" node of EXPLAIN (ANALYZE, FORMAT JSON),
// that reads relation. A probe is an index scan of one of indexes, or a bitmap heap scan whose
// bitmap is one Bitmap Index Scan of one of them, whose condition names that index's first key
// column (explaintest.CondNamesFirstKey); anything else - a sequential scan, a scan of another
// index, an index read end to end - reads relation other than by the key the statement asks for.
func relationReads(t *testing.T, keys *explaintest.IndexKeys, plan json.RawMessage, relation string, indexes ...string) planReads {
	t.Helper()
	reads := planReads{probesOf: map[string]float64{}}
	bitmaps := explaintest.BitmapHeapScans(t, plan, relation)
	for _, node := range explaintest.Nodes(t, plan) {
		if node.Relation != relation {
			continue
		}
		read := fmt.Sprintf("%s ran %.0f time(s), %.0f row(s) each", node, node.Loops, node.Rows)
		through, cond := node.Index, node.IndexCond
		probe := node.Type == "Index Scan" || node.Type == "Index Only Scan"
		if node.Type == "Bitmap Heap Scan" {
			scan := bitmaps[0]
			bitmaps = bitmaps[1:]
			if probe = scan.Bitmap.Type == "Bitmap Index Scan" && len(scan.BitmapIndexScans) == 1; probe {
				through, cond = scan.BitmapIndexScans[0].Index, scan.BitmapIndexScans[0].IndexCond
				read += " through " + through
			}
		}
		reads.rows += node.Rows * node.Loops
		if !probe || !slices.Contains(indexes, through) || cond == "" || !explaintest.CondNamesFirstKey(cond, keys.FirstKey(t, through)) {
			reads.unprobed = append(reads.unprobed, read+": "+relation+" is read other than by a probe of the key of "+strings.Join(indexes, " or "))
			reads.unprobedLoops += node.Loops
			continue
		}
		reads.probed = append(reads.probed, read+" under "+cond)
		reads.probeLoops += node.Loops
		reads.probesOf[through] += node.Loops
	}
	return reads
}

// seedEventPlan writes the seed TestTheCommentPassesEventReadsProbeTheirIndexes reads (the constants
// above say what it holds) and analyzes the tables its reads plan over.
func seedEventPlan(t *testing.T, pool *store.Pool) {
	t.Helper()
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('BEV', 'Comment events', 'alice')
	`); err != nil {
		t.Fatalf("seed project BEV: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank)
		select 'BEV-' || i, 'BEV', i, 'Issue ' || i, '{"kind":"user","id":"alice"}', 'U'
		from generate_series(1, $1::int) i
	`, eventPlanIssues); err != nil {
		t.Fatalf("seed the issues: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		insert into comments (issue_key, author, body)
		select 'BEV-' || (1 + i % $1::int), '{"kind":"user","id":"alice"}', 'Comment ' || i
		from generate_series(1, $2::int) i
	`, eventPlanIssues, eventPlanComments); err != nil {
		t.Fatalf("write the comments naming no node: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		insert into events (issue_key, seq, type, actor, payload, notify)
		select c.issue_key, 100 + row_number() over (partition by c.issue_key order by c.id), 'comment.created',
		       '{"kind":"user","id":"alice"}', jsonb_build_object('id', c.id::text), false
		from comments c where c.issue_key like 'BEV-%'
	`); err != nil {
		t.Fatalf("record each comment's comment.created event: %v", err)
	}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select set_config('dispatch.mirroring', 'on', true)`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			insert into comments (issue_key, author, body, moved)
			select 'BEV-' || (1 + i % $1::int), '{"kind":"user","id":"alice"}', 'Moved post ' || i, true
			from generate_series(1, $2::int) i
		`, eventPlanIssues, eventPlanMovedPosts); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			insert into events (issue_key, seq, type, actor, payload, notify)
			select c.issue_key, 10000 + row_number() over (partition by c.issue_key order by c.id), 'message.created',
			       '{"kind":"user","id":"alice"}', jsonb_build_object('id', c.id::text), false
			from comments c where c.issue_key like 'BEV-%' and c.moved
		`)
		return err
	}); err != nil {
		t.Fatalf("write the moved posts naming no node and their messages' message.created events: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		insert into events (issue_key, seq, type, actor, payload, notify)
		select 'BEV-' || (1 + i % $2::int), 1000 + i, 'issue.updated', '{"kind":"user","id":"alice"}', jsonb_build_object('n', i), false
		from generate_series(1, $1::int) i
	`, eventPlanFiller, eventPlanIssues); err != nil {
		t.Fatalf("record the filler events: %v", err)
	}
	if err := testdb.ExecSetupMaintenance(ctx, pool, `analyze events, comments, issues`); err != nil {
		t.Fatalf("analyze the seeded tables: %v", err)
	}
}

// eventsByKey reads query, a select of a key and an event id, into a map.
func eventsByKey(t *testing.T, pool *store.Pool, query string) map[string]int64 {
	t.Helper()
	rows, err := pool.Query(context.Background(), query)
	if err != nil {
		t.Fatalf("read the seeded events: %v", err)
	}
	defer rows.Close()
	events := map[string]int64{}
	for rows.Next() {
		var key string
		var id int64
		if err := rows.Scan(&key, &id); err != nil {
			t.Fatalf("read a seeded event: %v", err)
		}
		events[key] = id
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the seeded events: %v", err)
	}
	return events
}

// requireSameEvents fails unless got, what batch answered for each row, holds exactly want, the
// event the seed recorded for each, and want holds the count rows the seed wrote: a batch that
// answered the sentinel, or a seed that wrote no event, would leave the plans below about reads
// that find nothing.
func requireSameEvents(t *testing.T, batch string, got, want map[string]int64, count int) {
	t.Helper()
	if len(want) != count {
		t.Fatalf("the seed recorded an event for %d rows of %s, want %d", len(want), batch, count)
	}
	if len(got) != len(want) {
		t.Errorf("%s answered %d rows, want %d", batch, len(got), len(want))
	}
	for key, event := range want {
		if got[key] != event {
			t.Errorf("%s answered event %d for %s, want %d, the event that recorded it", batch, got[key], key, event)
		}
	}
}
