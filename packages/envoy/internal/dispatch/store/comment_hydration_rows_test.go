package store_test

import (
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestCommentHydrationSettlementReadsOnlyAffectedAncestry(t *testing.T) {
	t.Parallel()
	const (
		population      = 10000
		readBound       = int64(100)
		specID          = "11111111-1111-4111-8111-111111111111"
		notesID         = "22222222-2222-4222-8222-222222222222"
		unrelatedSpecID = "33333333-3333-4333-8333-333333333333"
		rootID          = "44444444-4444-4444-8444-444444444444"
		parentID        = "55555555-5555-4555-8555-555555555555"
		unrelatedRootID = "66666666-6666-4666-8666-666666666666"
		sourceMessageID = "77777777-7777-4777-8777-777777777777"
		quotedBlock     = "message/" + sourceMessageID + "#b1"
	)
	replyParent := parentID
	notesDocument := notesID
	ctx := testwait.Context(t)
	db := store.OpenMigratedTestStoreForTest(t, store.LatestMigrationVersionForTest())
	seed, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the fixture transaction: %v", err)
	}
	defer func() { _ = seed.Rollback(ctx) }()
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := seed.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("seed the fixture: %v", err)
		}
	}
	exec(`insert into projects (key, name, default_assignee)
				values ('CROWS', 'Comment rows read', 'alice')`)
	exec(`insert into issues (key, project_key, number, title, created_by, rank) values
				('CROWS-1', 'CROWS', 1, 'Measured issue', '{"kind":"user","id":"alice"}', 'a'),
				('CROWS-2', 'CROWS', 2, 'Unrelated issue', '{"kind":"user","id":"alice"}', 'b')`)
	exec(`insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by) values
				($1::uuid, 'CROWS-1', 'CROWS', 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}'),
				($2::uuid, 'CROWS-1', 'CROWS', 'notes', 'notes.md', 'doc', false, '{"kind":"user","id":"alice"}'),
				($3::uuid, 'CROWS-2', 'CROWS', 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}')`,
		specID, notesID, unrelatedSpecID)
	exec(`insert into comments (id, issue_key, author, body, anchor) values
				($1::uuid, 'CROWS-1', '{"kind":"user","id":"alice"}', 'Target root.', jsonb_build_object('artifact_id', $2::text)),
				($3::uuid, 'CROWS-2', '{"kind":"user","id":"alice"}', 'Unrelated root.', null)`,
		rootID, notesID, unrelatedRootID)
	exec(`insert into comments (id, issue_key, author, body, reply_to)
				values ($1::uuid, 'CROWS-1', '{"kind":"user","id":"alice"}', 'Target parent.', $2::uuid)`, parentID, rootID)
	exec(`insert into comments (issue_key, author, body, reply_to)
				select 'CROWS-2', '{"kind":"user","id":"alice"}', 'Unrelated reply ' || g, $1::uuid
				from generate_series(1, $2::int) g`, unrelatedRootID, population)
	exec(`insert into messages (issue_key, author, body)
				select 'CROWS-2', '{"kind":"user","id":"alice"}', 'Unrelated message ' || g
				from generate_series(1, $1::int) g`, population)
	exec(`insert into messages (id, issue_key, author, body)
				values ($1::uuid, 'CROWS-1', '{"kind":"user","id":"alice"}', 'Quoted source.')`, sourceMessageID)
	exec(`insert into message_blocks (message_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_at)
				values ($1::uuid, 'b1', $2, 0, 'paragraph', repeat('0', 64), 'Quoted source.', now(), now())`,
		sourceMessageID, quotedBlock)
	if err := seed.Commit(ctx); err != nil {
		t.Fatalf("commit the fixture through its real settlement: %v", err)
	}
	for _, table := range []string{"comments", "messages"} {
		if _, err := db.Pool.Exec(ctx, "analyze public."+table); err != nil {
			t.Fatalf("analyze %s: %v", table, err)
		}
	}
	var replies, messages int
	if err := db.Pool.QueryRow(ctx, `select
				(select count(*) from comments where issue_key = 'CROWS-2' and reply_to = $1::uuid),
				(select count(*) from messages where issue_key = 'CROWS-2')`, unrelatedRootID).Scan(&replies, &messages); err != nil {
		t.Fatalf("read the unrelated population: %v", err)
	}
	if replies != population || messages != population {
		t.Fatalf("fixture has %d unrelated replies and %d messages, want %d of each", replies, messages, population)
	}

	for _, tc := range []struct {
		name        string
		replyTo     *string
		anchor      *string
		quotedBlock string
		documentID  string
		ancestors   []string
		markOnly    bool
		scopeChange bool
	}{
		{name: "root", documentID: specID},
		{name: "anchored", anchor: &notesDocument, documentID: notesID},
		{name: "reply", replyTo: &replyParent, documentID: notesID, ancestors: []string{parentID, rootID}},
		{name: "message_quote", replyTo: &replyParent, quotedBlock: quotedBlock, documentID: notesID, ancestors: []string{parentID, rootID}},
		{name: "mark_only", markOnly: true},
		{name: "scope_change", scopeChange: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, err := pgx.ConnectConfig(ctx, db.Pool.Config().ConnConfig.Copy())
			if err != nil {
				t.Fatalf("open a fresh writer connection: %v", err)
			}
			defer func() { _ = conn.Close(ctx) }()
			var trackCounts bool
			if err := conn.QueryRow(ctx, `select current_setting('track_counts')::boolean`).Scan(&trackCounts); err != nil {
				t.Fatalf("read track_counts: %v", err)
			}
			if !trackCounts {
				t.Fatal("the rows-read regression requires track_counts = on")
			}
			tx, err := conn.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the measured write: %v", err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			var beforeWatermark, beforeUnrelatedWatermark, beforeParentMark int64
			if err := tx.QueryRow(ctx, `select
						(select seq from comment_watermarks where issue_key = 'CROWS-1'),
						(select seq from comment_watermarks where issue_key = 'CROWS-2'),
						(select seq from comment_list_marks where issue_key = 'CROWS-1' and comment_id = $1::uuid)`,
				parentID).Scan(&beforeWatermark, &beforeUnrelatedWatermark, &beforeParentMark); err != nil {
				t.Fatalf("read the marks before the write: %v", err)
			}
			read := func() [2]int64 {
				t.Helper()
				var counts [2]int64
				if err := tx.QueryRow(ctx, `select
							coalesce(sum(pg_stat_get_xact_tuples_returned(counted.relation)) filter (where counted.source = 'public.comments'::regclass), 0)::bigint,
							coalesce(sum(pg_stat_get_xact_tuples_returned(counted.relation)) filter (where counted.source = 'public.messages'::regclass), 0)::bigint
							from (select c.oid, c.oid from pg_class c
								union all
								select i.indrelid, i.indexrelid from pg_index i) as counted (source, relation)
							where counted.source in ('public.comments'::regclass, 'public.messages'::regclass)`).Scan(&counts[0], &counts[1]); err != nil {
					t.Fatalf("read the writer's transaction row counters: %v", err)
				}
				return counts
			}
			before := read()
			if tc.markOnly {
				missing := uuid.NewString()
				if _, err := tx.Exec(ctx, `select comment_list_mark('CROWS-2', null, $1::uuid),
					comment_list_mark('CROWS-2', null, $2::uuid)`, rootID, missing); err != nil {
					t.Fatalf("record the present and absent mark-only comments: %v", err)
				}
				if _, err := tx.Exec(ctx, `select kept_values_settle_now()`); err != nil {
					t.Fatalf("settle the mark-only write: %v", err)
				}
				after := read()
				delta := [2]int64{after[0] - before[0], after[1] - before[1]}
				t.Logf("%d unrelated replies and messages: mark-only settlement read comments=%d messages=%d (table rows and index entries)",
					population, delta[0], delta[1])
				if delta[0] <= 0 {
					t.Errorf("mark-only settlement read %d comment rows, want an observable current-owner read", delta[0])
				}
				for i, table := range []string{"comments", "messages"} {
					if delta[i] < 0 || delta[i] > readBound {
						t.Errorf("mark-only settlement read %d %s rows with %d unrelated replies and messages, want 0 through %d",
							delta[i], table, population, readBound)
					}
				}
				var watermark, savedWatermark, currentMark, savedMark, missingMark, parentMark int64
				var shared int
				var affected, missingFact bool
				if err := tx.QueryRow(ctx, `select
					(select seq from comment_watermarks where issue_key = 'CROWS-1'),
					(select seq from comment_watermarks where issue_key = 'CROWS-2'),
					coalesce((select seq from comment_list_marks where issue_key = 'CROWS-1' and comment_id = $1::uuid), 0),
					coalesce((select seq from comment_list_marks where issue_key = 'CROWS-2' and comment_id = $1::uuid), 0),
					coalesce((select seq from comment_list_marks where issue_key = 'CROWS-2' and comment_id = $2::uuid), 0),
					(select seq from comment_list_marks where issue_key = 'CROWS-1' and comment_id = $3::uuid),
					(select count(*) from pg_temp.comment_hydration_identities
						where identity in ('comment/' || $1::text, 'comment/' || $2::text) and not exclusive_guard),
					exists(select 1 from pg_temp.comment_hydration_affected),
					exists(select 1 from comment_scope_facts where comment_id = $2::uuid)
						or exists(select 1 from comment_scope_dependencies where comment_id = $2::uuid)`,
					rootID, missing, parentID).Scan(&watermark, &savedWatermark, &currentMark, &savedMark,
					&missingMark, &parentMark, &shared, &affected, &missingFact); err != nil {
					t.Fatalf("read the mark-only owners, identities and unaffected facts: %v", err)
				}
				if watermark <= beforeWatermark || currentMark <= beforeWatermark ||
					savedWatermark <= beforeUnrelatedWatermark || savedMark <= beforeUnrelatedWatermark || missingMark <= beforeUnrelatedWatermark {
					t.Errorf("mark-only current owner watermark/mark=%d/%d, saved owner watermark/present/absent=%d/%d/%d; want advances above %d and %d",
						watermark, currentMark, savedWatermark, savedMark, missingMark, beforeWatermark, beforeUnrelatedWatermark)
				}
				if parentMark != beforeParentMark || shared != 2 || affected || missingFact {
					t.Errorf("mark-only parent mark=%d (was %d), shared present/absent identities=%d, affected facts=%t, absent fact/dependency=%t; want unchanged, 2, false, false",
						parentMark, beforeParentMark, shared, affected, missingFact)
				}
				return
			}
			if tc.scopeChange {
				if _, err := tx.Exec(ctx, `update comments set anchor = null where id = $1::uuid`, rootID); err != nil {
					t.Fatalf("clear the parent comment's anchor: %v", err)
				}
				if _, err := tx.Exec(ctx, `select kept_values_settle_now()`); err != nil {
					t.Fatalf("settle the structural scope change: %v", err)
				}
				after := read()
				delta := [2]int64{after[0] - before[0], after[1] - before[1]}
				t.Logf("%d unrelated replies and messages: structural UPDATE plus settlement read comments=%d messages=%d (table rows and index entries)",
					population, delta[0], delta[1])
				if delta[0] <= 0 {
					t.Errorf("structural scope change read %d comment rows, want an observable source read", delta[0])
				}
				for i, table := range []string{"comments", "messages"} {
					if delta[i] < 0 || delta[i] > readBound {
						t.Errorf("structural scope change read %d %s rows with %d unrelated replies and messages, want 0 through %d",
							delta[i], table, population, readBound)
					}
				}
				var rootDoc, parentDoc string
				var watermark, rootMark, parentMark, unrelatedWatermark int64
				if err := tx.QueryRow(ctx, `select
					(select document_id::text from comment_scope_facts where comment_id = $1::uuid),
					(select document_id::text from comment_scope_facts where comment_id = $2::uuid),
					(select seq from comment_watermarks where issue_key = 'CROWS-1'),
					(select seq from comment_list_marks where issue_key = 'CROWS-1' and comment_id = $1::uuid),
					(select seq from comment_list_marks where issue_key = 'CROWS-1' and comment_id = $2::uuid),
					(select seq from comment_watermarks where issue_key = 'CROWS-2')`,
					rootID, parentID).Scan(&rootDoc, &parentDoc, &watermark, &rootMark, &parentMark, &unrelatedWatermark); err != nil {
					t.Fatalf("read the settled scope and marks after anchor removal: %v", err)
				}
				if rootDoc != specID || parentDoc != specID {
					t.Errorf("settled root/parent documents = %q/%q, want %q/%q", rootDoc, parentDoc, specID, specID)
				}
				if watermark <= beforeWatermark || rootMark <= beforeWatermark || parentMark <= beforeParentMark ||
					max(rootMark, parentMark) != watermark {
					t.Errorf("settled watermark/rootMark/parentMark = %d/%d/%d, want both marks advanced and the newest at the watermark",
						watermark, rootMark, parentMark)
				}
				if unrelatedWatermark != beforeUnrelatedWatermark {
					t.Errorf("unrelated watermark moved %d -> %d", beforeUnrelatedWatermark, unrelatedWatermark)
				}
				return
			}
			id := uuid.NewString()
			if _, err := tx.Exec(ctx, `insert into comments (id, issue_key, author, body, reply_to, anchor, replies_to_block)
						values ($1::uuid, 'CROWS-1', '{"kind":"user","id":"alice"}', 'Measured comment.', $2::uuid,
							case when $3::text is not null then jsonb_build_object('artifact_id', $3::text) end, nullif($4::text, ''))`,
				id, tc.replyTo, tc.anchor, tc.quotedBlock); err != nil {
				t.Fatalf("insert the measured comment: %v", err)
			}
			if _, err := tx.Exec(ctx, `select kept_values_settle_now()`); err != nil {
				t.Fatalf("settle the measured write: %v", err)
			}
			after := read()
			delta := [2]int64{after[0] - before[0], after[1] - before[1]}
			t.Logf("%d unrelated replies and messages: INSERT plus settlement read comments=%d messages=%d (table rows and index entries)",
				population, delta[0], delta[1])
			if delta[0] <= 0 {
				t.Errorf("the write and settlement read %d comment rows, want an observable source read", delta[0])
			}
			if tc.quotedBlock != "" && delta[1] <= 0 {
				t.Errorf("the quoted reply read %d message rows, want an observable source read", delta[1])
			}
			for i, table := range []string{"comments", "messages"} {
				if delta[i] < 0 || delta[i] > readBound {
					t.Errorf("INSERT plus settlement read %d %s rows with %d unrelated replies and messages, want 0 through %d",
						delta[i], table, population, readBound)
				}
			}

			var documentID string
			var ordinaryFact bool
			var dependencies []string
			if err := tx.QueryRow(ctx, `select document_id::text,
						author_key is null and not blocked and edited_at is null and deleted_at is null
							and deleted_by is null and status_projects = '{}'::text[],
						array(select dependency from comment_scope_dependencies where comment_id = $1::uuid order by dependency)
						from comment_scope_facts where comment_id = $1::uuid`, id).Scan(&documentID, &ordinaryFact, &dependencies); err != nil {
				t.Fatalf("read the settled scope fact: %v", err)
			}
			if documentID != tc.documentID || !ordinaryFact {
				t.Errorf("settled scope is document %q with ordinary fields %t, want document %q with ordinary fields true",
					documentID, ordinaryFact, tc.documentID)
			}
			wantDependencies := []string{"comment/" + id}
			if tc.replyTo == nil && tc.anchor == nil {
				wantDependencies = append(wantDependencies, "spec/CROWS-1")
			}
			for _, ancestor := range tc.ancestors {
				wantDependencies = append(wantDependencies, "comment/"+ancestor)
			}
			if tc.quotedBlock != "" {
				wantDependencies = append(wantDependencies, "message/"+id, "message/"+sourceMessageID,
					"spec/CROWS-1", "artifact/"+specID)
			}
			slices.Sort(wantDependencies)
			if !slices.Equal(dependencies, wantDependencies) {
				t.Errorf("settled dependencies = %q, want %q", dependencies, wantDependencies)
			}
			var watermark, mark, parentMark, unrelatedWatermark int64
			if err := tx.QueryRow(ctx, `select
						(select seq from comment_watermarks where issue_key = 'CROWS-1'),
						(select seq from comment_list_marks where issue_key = 'CROWS-1' and comment_id = $1::uuid),
						(select seq from comment_list_marks where issue_key = 'CROWS-1' and comment_id = $2::uuid),
						(select seq from comment_watermarks where issue_key = 'CROWS-2')`,
				id, parentID).Scan(&watermark, &mark, &parentMark, &unrelatedWatermark); err != nil {
				t.Fatalf("read the settled list marks: %v", err)
			}
			if watermark <= beforeWatermark || mark != watermark {
				t.Errorf("settled watermark and new mark = (%d, %d), want equal values above %d", watermark, mark, beforeWatermark)
			}
			if parentMark != beforeParentMark || unrelatedWatermark != beforeUnrelatedWatermark {
				t.Errorf("unaffected parent mark and unrelated watermark moved (%d, %d) -> (%d, %d)",
					beforeParentMark, beforeUnrelatedWatermark, parentMark, unrelatedWatermark)
			}
		})
	}
}
