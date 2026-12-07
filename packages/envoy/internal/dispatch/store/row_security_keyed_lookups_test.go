package store

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestAKeyedReadOfAChildTableReadsLinearlyWhileAProjectIsPrivate measures a keyed read of each
// child table whose row-security policy calls an id-keyed rule function, as dispatch_app with a
// private project present and index and bitmap scans disabled in the statement's transaction, at
// 100 and 400 rows of that child table. Each parent table holds a fixed pool of 400 rows so the
// parent's scan size stays constant while the child table grows fourfold. With a rule tested in a
// WHERE clause beside the key equality, the planner runs the cheap rule on every parent row before
// the key and shared buffer reads grow quadratically (about 16x); with the rule evaluated only on
// the row the key matches, they grow linearly (at most 6x).
func TestAKeyedReadOfAChildTableReadsLinearlyWhileAProjectIsPrivate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	system := openMigratedTestStore(t, latestVersion)
	request, err := OpenRequestPool(ctx, system.Pool)
	if err != nil {
		t.Fatalf("open request pool: %v", err)
	}
	t.Cleanup(request.Close)

	const (
		smallCount = 100
		largeCount = 400
		maxGrowth  = 6.0
	)

	// Seed a fixed pool of 400 parent rows for every table that an id-keyed rule function reads,
	// under a public project (PUB) beside a private project (PRIV). Where a child table's policy
	// chains through an intermediate parent (artifacts, comments, asks, messages, events,
	// check_results, workflow_nodes), those 400 parents belong to one issue (PUB-1), isolating the
	// growth of the rewritten lookup under test while issue_external_links and workflow_nodes test
	// the 400-row issues table directly.
	seedParents := []string{
		`insert into projects (key, name, default_assignee, visibility)
			values ('PUB', 'Public', 'alice@example.com', 'public'),
				('PRIV', 'Private', 'alice@example.com', 'private')`,
		fmt.Sprintf(`insert into issues (key, project_key, number, title, created_by, rank)
			select 'PUB-' || n, 'PUB', n, 'Issue ' || n, '{"kind":"user","id":"alice@example.com"}', 'm' || lpad(n::text, 4, '0')
			from generate_series(1, %d) n`, largeCount),
		fmt.Sprintf(`insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by)
			select ('00000000-0000-4000-b000-' || lpad(n::text, 12, '0'))::uuid, 'PUB-1', 'PUB',
				'doc-' || n, 'doc-' || n || '.md', 'doc', false, '{"kind":"user","id":"alice@example.com"}'
			from generate_series(1, %d) n`, largeCount),
		fmt.Sprintf(`insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
			select '00000000-0000-4000-b000-000000000001'::uuid, 'b-' || n, 'PUB-1/doc-1#b-' || n,
				'paragraph', 'sha', 'excerpt', 1, now()
			from generate_series(1, %d) n`, largeCount),
		fmt.Sprintf(`insert into comments (id, issue_key, author, body)
			select ('00000000-0000-4000-c000-' || lpad(n::text, 12, '0'))::uuid, 'PUB-1',
				'{"kind":"user","id":"alice@example.com"}', 'comment ' || n
			from generate_series(1, %d) n`, largeCount),
		fmt.Sprintf(`insert into asks (id, issue_key, author, question, options)
			select ('00000000-0000-4000-a000-' || lpad(n::text, 12, '0'))::uuid, 'PUB-1',
				'{"kind":"user","id":"alice@example.com"}', 'ask ' || n, '[]'::jsonb
			from generate_series(1, %d) n`, largeCount),
		fmt.Sprintf(`insert into messages (id, issue_key, author, body, target)
			select ('00000000-0000-4000-d000-' || lpad(n::text, 12, '0'))::uuid, 'PUB-1',
				'{"kind":"user","id":"alice@example.com"}', 'message ' || n, 'session:s1'
			from generate_series(1, %d) n`, largeCount),
		fmt.Sprintf(`insert into events (issue_key, seq, type, actor, payload, notify)
			select 'PUB-1', n, 'issue.updated', '{"kind":"user","id":"alice@example.com"}', '{}'::jsonb, false
			from generate_series(1, %d) n`, largeCount),
		fmt.Sprintf(`insert into going_requests (id, author, project, words, created_at, ends_at)
			select ('00000000-0000-4000-9000-' || lpad(n::text, 12, '0'))::uuid,
				'{"kind":"user","id":"alice@example.com"}', 'PUB', 'question ' || n, now(), now() + interval '1 hour'
			from generate_series(1, %d) n`, largeCount),
		fmt.Sprintf(`insert into check_results (id, issue_key, check_issue_key, check_artifact_id, check_block_id,
				check_version, check_sha256, role, surface, run, observed, commit_sha, negative_control,
				failed, skipped, excluded, verdict, screenshots, session, actor, check_subject, check_program)
			select ('00000000-0000-4000-8000-' || lpad(n::text, 12, '0'))::uuid, 'PUB-1', 'PUB-1',
				'00000000-0000-4000-b000-000000000001'::uuid, 'b-1', 1, 'sha', 'tester', 'local', 'r1', 'ok',
				repeat('a', 40), 'ctrl', 0, 0, 0, 'pass', '{}', 's1', '{"kind":"user","id":"alice@example.com"}', 'subj', 'prog'
			from generate_series(1, %d) n`, largeCount),
		fmt.Sprintf(`insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
			select 'step', 'step-' || n, 'step', 'open', 'open', jsonb_build_object('issue', 'PUB-1'), now(),
				'{"kind":"user","id":"alice@example.com"}', 0
			from generate_series(1, %d) n`, largeCount),
		fmt.Sprintf(`insert into search_records (id, searched_at, source, caller_kind, caller_id, client, words,
				words_cut, filters, keywords_only, page_limit, page_offset, broadened, shape, result_kinds,
				result_ids, steps, total_us, status, pipeline_version)
			select ('00000000-0000-4000-e000-' || lpad(n::text, 12, '0'))::uuid, now(), '/api/v1/search',
				'user', 'bob@example.com', 'web', 'hello', false, '{"projects":["PUB"]}'::jsonb, true, 10, 0,
				false, 'keyword', '{}', '{}', '[]'::jsonb, 100, 'ok', '1'
			from generate_series(1, %d) n`, largeCount),
	}
	for _, stmt := range seedParents {
		if _, err := system.Pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("seed parent rows (%s): %v", stmt[:min(len(stmt), 80)], err)
		}
	}

	var firstEventID int64
	if err := system.Pool.QueryRow(ctx, `select min(id) from events`).Scan(&firstEventID); err != nil {
		t.Fatalf("read first event id: %v", err)
	}

	// Open viewer in a deployment with a private project; leaving Sees empty forces
	// dispatch_sees_project to probe public.projects on every evaluation, exercising the full
	// lookup chain.
	viewer := model.Viewer{Person: "bob@example.com", Open: true, AnyPrivate: true}
	viewerCtx := WithViewer(ctx, viewer)

	measureBuffers := func(t *testing.T, query string, args ...any) int64 {
		t.Helper()
		tx, err := request.Begin(viewerCtx)
		if err != nil {
			t.Fatalf("begin request tx: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, `set local enable_indexscan = off`); err != nil {
			t.Fatalf("disable indexscan: %v", err)
		}
		if _, err := tx.Exec(ctx, `set local enable_bitmapscan = off`); err != nil {
			t.Fatalf("disable bitmapscan: %v", err)
		}
		var raw []byte
		if err := tx.QueryRow(ctx, `explain (analyze, buffers, format json) `+query, args...).Scan(&raw); err != nil {
			t.Fatalf("explain (%s): %v", query, err)
		}
		var doc []struct {
			Plan struct {
				SharedHitBlocks  int64   `json:"Shared Hit Blocks"`
				SharedReadBlocks int64   `json:"Shared Read Blocks"`
				ActualRows       float64 `json:"Actual Rows"`
			} `json:"Plan"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil || len(doc) == 0 {
			t.Fatalf("decode explain JSON: %v (%s)", err, string(raw))
		}
		if doc[0].Plan.ActualRows < 1 {
			t.Fatalf("expected keyed read to return at least 1 row, got %.0f for %s", doc[0].Plan.ActualRows, query)
		}
		return doc[0].Plan.SharedHitBlocks + doc[0].Plan.SharedReadBlocks
	}

	type childCase struct {
		table   string
		prepare func(t *testing.T, count int)
		query   string
		args    []any
	}

	execSystem := func(t *testing.T, sql string, args ...any) {
		t.Helper()
		if _, err := system.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("prepare child rows (%s): %v", sql[:min(len(sql), 80)], err)
		}
	}

	cases := []childCase{
		{
			table: "document_indexed_versions",
			prepare: func(t *testing.T, count int) {
				execSystem(t, `delete from document_indexed_versions`)
				execSystem(t, `insert into document_indexed_versions (artifact_id, version)
					select ('00000000-0000-4000-b000-' || lpad(n::text, 12, '0'))::uuid, 1
					from generate_series(1, $1) n`, count)
			},
			query: `select * from public.document_indexed_versions where artifact_id = $1::uuid`,
			args:  []any{"00000000-0000-4000-b000-000000000050"},
		},
		{
			table: "document_block_versions",
			prepare: func(t *testing.T, count int) {
				execSystem(t, `delete from document_block_versions`)
				execSystem(t, `insert into document_block_versions (artifact_id, version, store_owed_rule)
					select ('00000000-0000-4000-b000-' || lpad(n::text, 12, '0'))::uuid, 1, 0
					from generate_series(1, $1) n`, count)
			},
			query: `select * from public.document_block_versions where artifact_id = $1::uuid`,
			args:  []any{"00000000-0000-4000-b000-000000000050"},
		},
		{
			table: "message_block_state",
			prepare: func(t *testing.T, count int) {
				execSystem(t, `delete from message_block_state`)
				execSystem(t, `insert into message_block_state (message_id)
					select ('00000000-0000-4000-d000-' || lpad(n::text, 12, '0'))::uuid
					from generate_series(1, $1) n`, count)
			},
			query: `select * from public.message_block_state where message_id = $1::uuid`,
			args:  []any{"00000000-0000-4000-d000-000000000050"},
		},
		{
			table: "comment_block_state",
			prepare: func(t *testing.T, count int) {
				execSystem(t, `delete from comment_block_state`)
				execSystem(t, `insert into comment_block_state (comment_id, revision, next_block)
					select ('00000000-0000-4000-c000-' || lpad(n::text, 12, '0'))::uuid, 1, 1
					from generate_series(1, $1) n`, count)
			},
			query: `select * from public.comment_block_state where comment_id = $1::uuid`,
			args:  []any{"00000000-0000-4000-c000-000000000050"},
		},
		{
			table: "message_deliveries",
			prepare: func(t *testing.T, count int) {
				execSystem(t, `delete from message_deliveries`)
				execSystem(t, `insert into message_deliveries (message_id, attempt, delivery, session_id, state, duplicate)
					select ('00000000-0000-4000-d000-' || lpad(n::text, 12, '0'))::uuid, 1, 'btw', 's1', 'sent', false
					from generate_series(1, $1) n`, count)
			},
			query: `select * from public.message_deliveries where message_id = $1::uuid`,
			args:  []any{"00000000-0000-4000-d000-000000000050"},
		},
		{
			table: "ask_block_state",
			prepare: func(t *testing.T, count int) {
				execSystem(t, `delete from ask_block_state`)
				execSystem(t, `insert into ask_block_state (ask_id, revision, next_block)
					select ('00000000-0000-4000-a000-' || lpad(n::text, 12, '0'))::uuid, 1, 1
					from generate_series(1, $1) n`, count)
			},
			query: `select * from public.ask_block_state where ask_id = $1::uuid`,
			args:  []any{"00000000-0000-4000-a000-000000000050"},
		},
		{
			table: "issue_external_links",
			prepare: func(t *testing.T, count int) {
				execSystem(t, `delete from issue_external_links`)
				execSystem(t, `insert into issue_external_links (issue_key, url, kind)
					select 'PUB-' || n, 'https://example.com/pr/' || n, 'pr'
					from generate_series(1, $1) n`, count)
			},
			query: `select * from public.issue_external_links where issue_key = $1`,
			args:  []any{"PUB-50"},
		},
		{
			table: "outbox_role_copy_expiries",
			prepare: func(t *testing.T, count int) {
				execSystem(t, `delete from outbox_role_copy_expiries`)
				execSystem(t, `insert into outbox_role_copy_expiries (event_id, role, keep_attempt, copy_sequence, dedupe_key, kept_at, dropped_at, received_at)
					select id, 'architect', 1, id, 'k-' || id, now(), now(), now()
					from (select id from events order by id limit $1) e`, count)
			},
			query: `select * from public.outbox_role_copy_expiries where event_id = $1`,
			args:  []any{firstEventID + 49},
		},
		{
			table: "going_events",
			prepare: func(t *testing.T, count int) {
				execSystem(t, `delete from going_events`)
				execSystem(t, `insert into going_events (request_id, sequence, name, data, created_at)
					select ('00000000-0000-4000-9000-' || lpad(n::text, 12, '0'))::uuid, 1, 'step', '{}'::jsonb, now()
					from generate_series(1, $1) n`, count)
			},
			query: `select * from public.going_events where request_id = $1::uuid`,
			args:  []any{"00000000-0000-4000-9000-000000000050"},
		},
		{
			table: "check_result_retractions",
			prepare: func(t *testing.T, count int) {
				execSystem(t, `delete from check_result_retractions`)
				execSystem(t, `insert into check_result_retractions (result_id, reason, session, actor)
					select ('00000000-0000-4000-8000-' || lpad(n::text, 12, '0'))::uuid, 'stale', 's1', '{"kind":"user","id":"alice@example.com"}'
					from generate_series(1, $1) n`, count)
			},
			query: `select * from public.check_result_retractions where result_id = $1::uuid`,
			args:  []any{"00000000-0000-4000-8000-000000000050"},
		},
		{
			table: "workflow_tuples",
			prepare: func(t *testing.T, count int) {
				execSystem(t, `delete from workflow_tuples`)
				execSystem(t, `insert into workflow_tuples (seq, from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
					select n, 'step', 'step-' || n, 'part_of', 'issue', 'PUB-1', now(), '{"kind":"user","id":"alice@example.com"}', 0, true
					from generate_series(1, $1) n`, count)
			},
			query: `select * from public.workflow_tuples where from_kind = 'step' and from_id = $1`,
			args:  []any{"step-50"},
		},
		{
			table: "workflow_nodes",
			prepare: func(t *testing.T, count int) {
				execSystem(t, `delete from workflow_nodes where kind = 'plan'`)
				execSystem(t, `insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
					select 'plan', 'plan-' || n, 'plan', 'open', 'open', jsonb_build_object('issue', 'PUB-' || n), now(),
						'{"kind":"user","id":"alice@example.com"}', 0
					from generate_series(1, $1) n`, count)
			},
			query: `select * from public.workflow_nodes where kind = 'plan' and id = $1`,
			args:  []any{"plan-50"},
		},
		{
			table: "search_opened_hits",
			prepare: func(t *testing.T, count int) {
				execSystem(t, `delete from search_opened_hits`)
				execSystem(t, `insert into search_opened_hits (id, search_id, rank, kind, item_id, opened_at)
					select ('00000000-0000-4000-f000-' || lpad(n::text, 12, '0'))::uuid,
						('00000000-0000-4000-e000-' || lpad(n::text, 12, '0'))::uuid,
						1, 'issue', 'PUB-1', now()
					from generate_series(1, $1) n`, count)
			},
			query: `select * from public.search_opened_hits where search_id = $1::uuid`,
			args:  []any{"00000000-0000-4000-e000-000000000050"},
		},
		{
			table: "refs_to_artifact",
			prepare: func(t *testing.T, count int) {
				execSystem(t, `delete from refs`)
				execSystem(t, `insert into refs (from_kind, from_id, to_kind, to_id, kind)
					select 'issue', 'PUB-1', 'artifact', 'PUB-1/doc-' || n, 'mentions'
					from generate_series(1, $1) n`, count)
			},
			query: `select * from public.refs where from_kind = 'issue' and to_id = $1`,
			args:  []any{"PUB-1/doc-50"},
		},
		{
			table: "refs_to_block",
			prepare: func(t *testing.T, count int) {
				execSystem(t, `delete from refs`)
				execSystem(t, `insert into refs (from_kind, from_id, to_kind, to_id, kind)
					select 'issue', 'PUB-1', 'block', 'PUB-1/doc-1#b-' || n, 'mentions'
					from generate_series(1, $1) n`, count)
			},
			query: `select * from public.refs where from_kind = 'issue' and to_id = $1`,
			args:  []any{"PUB-1/doc-1#b-50"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.table, func(t *testing.T) {
			tc.prepare(t, smallCount)
			smallBuffers := measureBuffers(t, tc.query, tc.args...)

			tc.prepare(t, largeCount)
			largeBuffers := measureBuffers(t, tc.query, tc.args...)

			ratio := float64(largeBuffers) / float64(max(smallBuffers, 1))
			t.Logf("%s: %d rows -> %d shared buffers, %d rows -> %d shared buffers (%.2fx)",
				tc.table, smallCount, smallBuffers, largeCount, largeBuffers, ratio)
			if ratio > maxGrowth {
				t.Errorf("%s: shared buffers grew %.2fx from %d rows (%d buffers) to %d rows (%d buffers), above the %.0fx linear bound",
					tc.table, ratio, smallCount, smallBuffers, largeCount, largeBuffers, maxGrowth)
			}
		})
	}
}
