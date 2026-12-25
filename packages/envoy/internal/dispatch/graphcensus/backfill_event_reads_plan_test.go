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
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The seed of TestTheBackfillsEventReadsProbeTheirIndexes: eventPlanIssues issues, each with one
// document at eventPlanVersions versions and eventPlanBlocksPerVersion block rows naming no node
// changed at each version, and the artifact.version event of each version; eventPlanComments
// comments naming no node, each with the comment.created event that stored it, and
// eventPlanEditedRoles of them edited to mention a role of their own, with the comment.edited
// event of each edit, the one event that names that role; eventPlanMovedPosts comments the copy
// carried from a message, naming no node, each with the message.created event of its message; and
// eventPlanFiller events of another type. The blocks and the comments each fit in one batch
// (backfillBatch), so the first batch of each read reaches every one of them, and the filler makes
// a read of events whole cost the planner more than a probe of an index's key, as it does on any
// deployment's events.
const (
	eventPlanIssues           = 20
	eventPlanVersions         = 3
	eventPlanBlocksPerVersion = 2
	eventPlanComments         = 50
	eventPlanEditedRoles      = 3
	eventPlanMovedPosts       = 20
	eventPlanFiller           = 5000
)

// eventPlanEditedRole begins the name of each role an edit of the seed mentions.
const eventPlanEditedRole = "bev-edited-"

// eventPlanRead is one of the backfill's reads of events, each index it must probe for the events
// it reads, and how many times the plan must run each probe for the seed: once for each row of the
// first batch it reads an event for.
type eventPlanRead struct {
	name      string
	probes    map[string]float64
	statement explaintest.Statement
}

// TestTheBackfillsEventReadsProbeTheirIndexes holds the reads of events the backfill makes for each
// batch to a probe of an index of their own: the block batch's read of the artifact.version event
// of each (document, version) of its rows (BlockRowsStatement, through
// events_artifact_version_number, migration 20261119020700), and the comment batch's read of the
// comment.created event of each of its comments (CommentRowsStatement, through
// events_comment_created_id, migration 20261119020800) and of the message.created event of each
// moved post among them (through events_message_state, migration 20261120140004). Without them
// each such read is a read of events whole, once per document version or comment of the run, which
// took the block pass 43.9 minutes over a seeded database of 270,529 blocks and 64,460 events,
// against 20.7 seconds over a tenth of that.
//
// The seed is read first, and each read must answer every block and comment it seeded with the
// event that recorded it, so the plans below are of reads that find their events. So must the role
// pass's read of the roles the log addressed (readRoleRows), which shares the census's row side
// (addressedRoles) and reads every event of the types that name a role, the comment.edited of an
// edit that adds a mention among them (dispatch://INFRA-7343, plan v9, W3's edit): it must answer
// each role an edit of the seed mentioned with that edit's event. No index narrows that read, so
// it has no plan held below. Then, with hash and merge joins off and under each plan-cache mode,
// every read of events in the analyzed plan must be a probe of one of the read's indexes by its
// first key, each run once for each row it reads an event for (relationReads). The control is the
// same read with each of those indexes dropped in turn inside the explaining transaction, as the
// database stood before its migration: it must plan, run, and fail the check under both modes with
// a read of events that ran. The block batch is explained from the empty address, as the backfill
// starts it, which explaintest once wrote as null, an empty batch whose events read never ran: the
// count of probes is what tells the two apart.
func TestTheBackfillsEventReadsProbeTheirIndexes(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	pool := database.Pool
	seedEventPlan(t, pool)

	wantBlockEvents := eventsByKey(t, pool, `
		select d.artifact_id::text || ' ' || d.block_id, e.id
		from document_blocks d
		join events e on e.type = 'artifact.version' and e.payload->>'artifact_id' = d.artifact_id::text
			and e.payload->'version'->>'number' = d.changed_version::text`)
	blocks, err := readBlockRows(ctx, database, "")
	if err != nil {
		t.Fatalf("read the first block batch: %v", err)
	}
	gotBlockEvents := map[string]int64{}
	for _, row := range blocks {
		gotBlockEvents[row.artifactID+" "+row.blockID] = row.event
	}
	requireSameEvents(t, "the block batch", gotBlockEvents, wantBlockEvents, eventPlanIssues*eventPlanVersions*eventPlanBlocksPerVersion)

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

	wantRoleEvents := eventsByKey(t, pool, `
		select substring(payload->'mentions'->0->>'target' from 6), id from events where type = 'comment.edited'`)
	roles, err := readRoleRows(ctx, database)
	if err != nil {
		t.Fatalf("read the role pass's rows: %v", err)
	}
	gotRoleEvents := map[string]int64{}
	for _, row := range roles {
		if strings.HasPrefix(row.name, eventPlanEditedRole) {
			gotRoleEvents[row.name] = row.event
		}
	}
	requireSameEvents(t, "the role pass", gotRoleEvents, wantRoleEvents, eventPlanEditedRoles)

	keys := explaintest.NewIndexKeys(pool)
	for _, read := range []eventPlanRead{{
		name:      "the block batch's read of each version's artifact.version event",
		probes:    map[string]float64{"events_artifact_version_number": eventPlanIssues * eventPlanVersions},
		statement: explaintest.Statement{SQL: BlockRowsStatement, Args: []any{"", backfillBatch, graphstore.NoEvent}},
	}, {
		// The comment.created probe runs for every comment of the batch, and the message.created
		// probe for each moved post among them, which has no comment.created.
		name: "the comment batch's read of each comment's comment.created event and each moved post's message.created event",
		probes: map[string]float64{
			"events_comment_created_id": eventPlanComments + eventPlanMovedPosts,
			"events_message_state":      eventPlanMovedPosts,
		},
		statement: explaintest.Statement{SQL: CommentRowsStatement, Args: []any{zeroUUID, backfillBatch, graphstore.NoEvent}},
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

// seedEventPlan writes the seed TestTheBackfillsEventReadsProbeTheirIndexes reads (the constants
// above say what it holds) and analyzes the tables its reads plan over.
func seedEventPlan(t *testing.T, pool *store.Pool) {
	t.Helper()
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('BEV', 'Backfill events', 'alice')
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
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		select key, 'BEV', 'spec', 'spec.md', 'doc', false, '{"kind":"user","id":"alice"}'
		from issues where project_key = 'BEV'
	`); err != nil {
		t.Fatalf("seed each issue's document: %v", err)
	}
	for version := 1; version <= eventPlanVersions; version++ {
		if _, err := pool.Exec(ctx, `
			insert into artifact_versions (artifact_id, number, markdown, authors)
			select id, $1::int, 'Version ' || $1::int || '.', '[{"kind":"user","id":"alice"}]'
			from artifacts where project_key = 'BEV'
		`, version); err != nil {
			t.Fatalf("write version %d of each document: %v", version, err)
		}
	}
	if _, err := pool.Exec(ctx, `
		insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
		select a.id, 'b' || v || '-' || k, a.ref_key || '#b' || v || '-' || k, 'paragraph', '', 'Block ' || v || '-' || k, v, now()
		from artifacts a cross join generate_series(1, $1::int) v cross join generate_series(1, $2::int) k
		where a.project_key = 'BEV'
	`, eventPlanVersions, eventPlanBlocksPerVersion); err != nil {
		t.Fatalf("write the block rows naming no node: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		insert into events (issue_key, seq, type, actor, payload, notify)
		select a.issue_key, v, 'artifact.version', '{"kind":"user","id":"alice"}',
		       jsonb_build_object('artifact_id', a.id::text, 'version', jsonb_build_object('number', v)), false
		from artifacts a cross join generate_series(1, $1::int) v
		where a.project_key = 'BEV'
	`, eventPlanVersions); err != nil {
		t.Fatalf("record each version's artifact.version event: %v", err)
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
	// The edits, each adding a mention of a role of its own, which only its comment.edited names:
	// the comment's mentions after the edit, as the edit's event lists them.
	if _, err := pool.Exec(ctx, `
		insert into events (issue_key, seq, type, actor, payload, notify)
		select c.issue_key, 900 + row_number() over (partition by c.issue_key order by c.id), 'comment.edited',
		       '{"kind":"user","id":"alice"}',
		       jsonb_build_object('id', c.id::text, 'mentions', jsonb_build_array(jsonb_build_object(
		           'target', 'role:' || $2::text || c.id::text, 'delivery', 'steer', 'session_id', null))), false
		from (select id, issue_key from comments where issue_key like 'BEV-%' order by id limit $1) c
	`, eventPlanEditedRoles, eventPlanEditedRole); err != nil {
		t.Fatalf("record the comment.edited event of each edit that adds a role's mention: %v", err)
	}
	// The moved posts, as the copy writes the comment of a message: under the mirroring guard,
	// marked moved and naming no node, each beside the message.created its message's writer appended.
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
	if err := testdb.ExecSetupMaintenance(ctx, pool, `analyze events, document_blocks, artifacts, comments, issues`); err != nil {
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
