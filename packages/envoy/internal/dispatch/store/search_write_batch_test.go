package store

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

const searchWriteBatchVersion = 20261230221348

func TestSearchWriteBatchMigrationPreservesState(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, searchWriteBatchVersion-1)
	seedCoreWithADefaultAssignee(t, database)
	up, err := migrationFiles.ReadFile("migrations/20261230221348_streamline_issue_search_upkeep.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	down, err := migrationFiles.ReadFile("migrations/20261230221348_streamline_issue_search_upkeep.down.sql")
	if err != nil {
		t.Fatal(err)
	}

	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	// Replaying within one transaction keeps now() and pg_current_xact_id() identical.
	searchWriteBatchExec(t, tx, "create replay transaction marker", `create temp table search_write_replay (marker boolean)`)
	before := replaySearchWrites(t, tx, nil, "before migration")
	searchWriteBatchExec(t, tx, "apply search upkeep migration", string(up))
	replaySearchWrites(t, tx, before, "after migration")
	searchWriteBatchExec(t, tx, "apply search upkeep rollback", string(down))
	replaySearchWrites(t, tx, before, "after rollback")
}

func TestPrimarySpecWriterWaitsForUpkeepBeforeTakingTheNextEmbedding(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, searchWriteBatchVersion)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	execFixture(t, ctx, database, "seed two primary specs without versions", `
		insert into projects (key, name, default_assignee) values ('RT', 'Lock test', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank) values
			('RT-1', 'RT', 1, 'First subject', '{"kind":"user","id":"alice"}', 'a'),
			('RT-2', 'RT', 2, 'Second subject', '{"kind":"user","id":"alice"}', 'b');
		insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by) values
			('abcd0000-0000-4000-8000-000000000001', 'RT-1', 'RT', 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}'),
			('abcd0000-0000-4000-8000-000000000002', 'RT-2', 'RT', 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}');
		update search_upkeep_state set marking = true, activated_at = clock_timestamp() where id`)

	worker, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the upkeep worker transaction: %v", err)
	}
	defer func() { _ = worker.Rollback(context.WithoutCancel(ctx)) }()
	var heldSlots int
	if err := worker.QueryRow(ctx, `
		select cardinality(public.search_upkeep_try_slots(array[
			public.search_upkeep_slot('issue', 'RT-1'), public.search_upkeep_slot('issue', 'RT-2')
		]))`).Scan(&heldSlots); err != nil || heldSlots != 2 {
		t.Fatalf("take two distinct upkeep slots: took %d, error %v", heldSlots, err)
	}

	writer, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("take a separate connection for the spec writer: %v", err)
	}
	writerPID := writer.Conn().PgConn().PID()
	written := make(chan error, 1)
	joined := make(chan struct{})
	t.Cleanup(func() {
		cancel()
		testwait.ReceiveInCleanup(t, "the spec writer to release its connection", joined)
	})
	go func() {
		defer close(joined)
		defer writer.Release()
		_, err := writer.Exec(ctx, `
			insert into artifact_versions (id, artifact_id, number, markdown, authors) values
				('abcd0000-0000-4000-8100-000000000001', 'abcd0000-0000-4000-8000-000000000001', 1, 'First new primary text', '[{"kind":"user","id":"alice"}]'),
				('abcd0000-0000-4000-8100-000000000002', 'abcd0000-0000-4000-8000-000000000002', 1, 'Second new primary text', '[{"kind":"user","id":"alice"}]')`)
		written <- err
	}()
	if err, early := awaitBlockedBy(t, database, worker.Conn().PgConn().PID(), writerPID, written); early {
		t.Fatalf("the spec writer returned before it waited on the upkeep slots: %v", err)
	}

	var id string
	if err := worker.QueryRow(ctx, `
		select id from public.embeddings where kind = 'issue' and id = 'RT-2' for share`).Scan(&id); err != nil {
		t.Fatalf("share-lock the second embedding while the writer waits on upkeep: %v", err)
	}
	if err := worker.Commit(ctx); err != nil {
		t.Fatalf("commit the upkeep worker: %v", err)
	}
	if err := testwait.Receive(t, "the two-spec write after upkeep releases its slots", written); err != nil {
		t.Fatalf("write both specs after upkeep: %v", err)
	}
	var versions int
	if err := database.Pool.QueryRow(ctx, `
		select count(*) from public.artifact_versions where id in (
			'abcd0000-0000-4000-8100-000000000001', 'abcd0000-0000-4000-8100-000000000002'
		)`).Scan(&versions); err != nil || versions != 2 {
		t.Fatalf("check both spec versions committed: found %d, error %v", versions, err)
	}
}

var searchWriteBatchSteps = []struct {
	name, sql, check string
	rows             int64
	owner            bool
}{
	{name: "insert one issue", rows: 1, sql: `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('CORE-1', 'CORE', 1, 'Harbor chart', '{"kind":"user","id":"alice"}', 'a')`},
	{name: "store retry state", rows: 1, owner: true, sql: `
		update embeddings set attempt_count = 4, confirmed_failures = 2, dead = true, dead_model = 'fixture-model',
			pending_since = '2020-01-01 UTC', next_attempt_at = '2020-01-02 UTC'
		where kind = 'issue' and id = 'CORE-1'`},
	{name: "upsert one unchanged title and insert two issues", rows: 3, sql: `
		insert into issues (key, project_key, number, title, created_by, rank) values
			('CORE-1', 'CORE', 1, 'Harbor chart', '{"kind":"user","id":"alice"}', 'a'),
			('CORE-3', 'CORE', 3, 'Mooring record', '{"kind":"user","id":"alice"}', 'c'),
			('CORE-2', 'CORE', 2, 'Depth survey', '{"kind":"user","id":"alice"}', 'b')
		on conflict (key) do update set title = excluded.title`, check: `
		select count(*) = 2 from embeddings where (id, text_snapshot) in
			(('CORE-2', 'Depth survey'), ('CORE-3', 'Mooring record')) and kind = 'issue'`},
	{name: "store a matched vector before writing its spec", rows: 1, owner: true, sql: `
		update embeddings set embedded_hash = content_hash, model = 'fixture-model', embedded_at = now(),
			embedding = ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector
		where kind = 'issue' and id = 'CORE-3'`, check: `
		select exists (select from search_coverage_issues where key = 'CORE-3' and matched)`},
	{name: "insert issue, spec and version in a writable CTE", rows: 1, sql: `
		with i as (
			insert into issues (key, project_key, number, title, created_by, rank)
			values ('CORE-4', 'CORE', 4, 'Signal log', '{"kind":"user","id":"alice"}', 'd') returning key
		), a as (
			insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by)
			select '00000000-0000-4000-8000-000000000004', key, 'CORE', 'spec', 'spec.md', 'doc', true,
				'{"kind":"user","id":"alice"}' from i returning id
		)
		insert into artifact_versions (id, artifact_id, number, markdown, authors)
		select '00000000-0000-4000-8100-000000000004', id, 1, 'Signals at dusk.',
			'[{"kind":"user","id":"alice"}]' from a`},
	{name: "insert two primary docs and a file", rows: 3, sql: `
		insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by) values
			('00000000-0000-4000-8000-000000000002', 'CORE-2', 'CORE', 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}'),
			('00000000-0000-4000-8000-000000000003', 'CORE-3', 'CORE', 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}'),
			('00000000-0000-4000-8000-000000000005', 'CORE-3', 'CORE', 'moorings-png', 'moorings.png', 'file', false, '{"kind":"user","id":"alice"}')`},
	{name: "insert versions for two primary specs in the issue transaction", rows: 4, sql: `
		insert into artifact_versions (id, artifact_id, number, markdown, mime, authors) values
			('00000000-0000-4000-8100-000000000002', '00000000-0000-4000-8000-000000000002', 1, 'Early draft.', null, '[{"kind":"user","id":"alice"}]'),
			('00000000-0000-4000-8100-000000000003', '00000000-0000-4000-8000-000000000003', 1, 'Anchors in the estuary.', null, '[{"kind":"user","id":"alice"}]'),
			('00000000-0000-4000-8300-000000000002', '00000000-0000-4000-8000-000000000002', 3, 'Contours below the shoal.', null, '[{"kind":"user","id":"alice"}]'),
			('00000000-0000-4000-8100-000000000005', '00000000-0000-4000-8000-000000000005', 1, null, 'image/png', '[{"kind":"user","id":"alice"}]')`, check: `
		select count(*) = 2 from embeddings where (id, text_snapshot) in
			(('CORE-2', E'Depth survey\n\nContours below the shoal.'),
			 ('CORE-3', E'Mooring record\n\nAnchors in the estuary.')) and kind = 'issue'`},
	{name: "insert a version below the latest", rows: 1, sql: `
		insert into artifact_versions (id, artifact_id, number, markdown, authors) values
			('00000000-0000-4000-8200-000000000002', '00000000-0000-4000-8000-000000000002', 2, 'Late draft.', '[{"kind":"user","id":"alice"}]')`},
	{name: "change a title", rows: 1, sql: `update issues set title = 'Soundings survey' where key = 'CORE-2'`},
	{name: "change only the issue creation time", rows: 1, sql: `
		update issues set created_at = now() - interval '1 day' where key = 'CORE-2'`},
	{name: "delete the latest version of a primary spec", rows: 1, sql: `
		delete from artifact_versions where id = '00000000-0000-4000-8300-000000000002'`},
	{name: "write an unchanged title after removing its latest spec", rows: 1, sql: `
		update issues set title = title where key = 'CORE-2'`, check: `
		select exists (select from embeddings where kind = 'issue' and id = 'CORE-2'
			and text_snapshot = E'Soundings survey\n\nLate draft.')`},
	{name: "delete the issue with retained embedding", rows: 1, sql: `delete from issues where key = 'CORE-1'`},
	{name: "recreate the issue with an unchanged embedding and missing coverage", rows: 1, sql: `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('CORE-1', 'CORE', 1, 'Harbor chart', '{"kind":"user","id":"alice"}', 'a')`, check: `
		select exists (select from search_coverage_issues where key = 'CORE-1' and has_text and dead)`},
	{name: "B: delete the issue with a dead embedding again", rows: 1, sql: `
		delete from issues where key = 'CORE-1'`},
	{name: "B: recreate the unchanged issue before inserting a fresh issue", rows: 2, sql: `
		insert into issues (key, project_key, number, title, created_by, rank) values
			('CORE-1', 'CORE', 1, 'Harbor chart', '{"kind":"user","id":"alice"}', 'a'),
			('CORE-11', 'CORE', 11, 'Tide table', '{"kind":"user","id":"alice"}', 'e')`},
	{name: "C: insert an issue to recreate with a changed title", rows: 1, sql: `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('CORE-21', 'CORE', 21, 'Buoy list', '{"kind":"user","id":"alice"}', 'f')`},
	{name: "C: delete the issue and retain its embedding", rows: 1, sql: `
		delete from issues where key = 'CORE-21'`},
	{name: "C: insert a fresh issue before recreating an issue with a changed title", rows: 2, sql: `
		insert into issues (key, project_key, number, title, created_by, rank) values
			('CORE-22', 'CORE', 22, 'Channel bearings', '{"kind":"user","id":"alice"}', 'g'),
			('CORE-21', 'CORE', 21, 'Revised buoy list', '{"kind":"user","id":"alice"}', 'f')`},
	{name: "E: match the embedding for CORE-3", rows: 1, owner: true, sql: `
		update embeddings set embedded_hash = content_hash, model = 'fixture-model',
			embedding = ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector
		where kind = 'issue' and id = 'CORE-3'`, check: `
		select exists (select from search_coverage_issues where key = 'CORE-3' and matched and not dead)`},
	{name: "E: mark the embedding for CORE-2 dead", rows: 1, owner: true, sql: `
		update embeddings set dead = true where kind = 'issue' and id = 'CORE-2'`, check: `
		select exists (select from search_coverage_issues where key = 'CORE-2' and dead and not matched)`},
	{name: "E: write a primary spec for the matched issue before the dead issue", rows: 2, sql: `
		insert into artifact_versions (id, artifact_id, number, markdown, authors) values
			('00000000-0000-4000-8400-000000000003', '00000000-0000-4000-8000-000000000003', 2, 'Anchors renewed.', '[{"kind":"user","id":"alice"}]'),
			('00000000-0000-4000-8400-000000000002', '00000000-0000-4000-8000-000000000002', 3, 'Contours renewed.', '[{"kind":"user","id":"alice"}]')`},
	{name: "D: insert two issues for a direct embedding update", rows: 2, sql: `
		insert into issues (key, project_key, number, title, created_by, rank) values
			('CORE-32', 'CORE', 32, 'Anchor log', '{"kind":"user","id":"alice"}', 'h'),
			('CORE-33', 'CORE', 33, 'Current log', '{"kind":"user","id":"alice"}', 'i')`},
	{name: "D: update retry state on two embeddings in one owner statement", rows: 2, owner: true, sql: `
		update embeddings set confirmed_failures = confirmed_failures + 1, pending_since = now() - interval '1 hour'
		where kind = 'issue' and id in ('CORE-32', 'CORE-33')`},
	{name: "F: start with a matched and dead embedding for a primary spec", rows: 1, owner: true, sql: `
		update embeddings set embedded_hash = content_hash, model = 'fixture-model', dead = true, dead_model = 'fixture-model',
			embedding = ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector
		where kind = 'issue' and id = 'CORE-4'`, check: `
		select exists (select from search_coverage_issues where key = 'CORE-4' and matched and dead)`},
	{name: "F: insert versions two and three of the same primary spec in one statement", rows: 2, sql: `
		insert into artifact_versions (id, artifact_id, number, markdown, authors) values
			('00000000-0000-4000-8200-000000000004', '00000000-0000-4000-8000-000000000004', 2, 'Signals before dawn.', '[{"kind":"user","id":"alice"}]'),
			('00000000-0000-4000-8300-000000000004', '00000000-0000-4000-8000-000000000004', 3, 'Signals at dawn.', '[{"kind":"user","id":"alice"}]')`},
	{name: "G: insert an issue for the update side of an issue upsert", rows: 1, sql: `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('CORE-41', 'CORE', 41, 'Breakwater log', '{"kind":"user","id":"alice"}', 'j')`},
	{name: "G: upsert a fresh issue before changing an existing title", rows: 2, sql: `
		insert into issues (key, project_key, number, title, created_by, rank) values
			('CORE-42', 'CORE', 42, 'Harbor lights', '{"kind":"user","id":"alice"}', 'k'),
			('CORE-41', 'CORE', 41, 'Revised breakwater log', '{"kind":"user","id":"alice"}', 'j')
		on conflict (key) do update set title = excluded.title`},
}

var searchWriteBatchTables = []string{
	"embeddings", "search_coverage_issues", "search_coverage_deltas", "search_coverage_counts",
	"search_upkeep_marks", "search_upkeep_mark_texts", "search_upkeep_window_slots", "search_upkeep_window_ages",
	"meaning_vectors", "meaning_vectors_owner_repairs",
	"search_term_queue", "search_items_queue", "issues", "issue_folds", "issues_never_appended",
	"artifacts", "artifact_versions", "artifact_version_counts", "document_search", "file_text",
	"document_block_versions", "refs_forms_owed", "refs_grammar_owed",
	"question_document_revisions", "question_version_revisions",
}

func replaySearchWrites(t *testing.T, tx pgx.Tx, before [][][]string, phase string) [][][]string {
	t.Helper()
	ctx := t.Context()
	replay, err := tx.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = replay.Rollback(context.WithoutCancel(ctx)) }()
	// Rollback does not undo nextval. Restart each sequence transactionally so the raw queue
	// IDs (including their order across different tables' triggers) remain comparable.
	for _, sequence := range []string{
		"search_coverage_deltas_id_seq", "search_upkeep_marks_id_seq", "meaning_vectors_owner_repairs_id_seq",
		"search_term_queue_id_seq", "search_items_queue_id_seq",
	} {
		searchWriteBatchExec(t, replay, "restart "+sequence, "alter sequence public."+sequence+" restart")
	}
	var xid string
	if err := replay.QueryRow(ctx, `insert into search_write_replay values (true) returning xmin::text`).Scan(&xid); err != nil {
		t.Fatalf("read the replay subtransaction's ID: %v", err)
	}
	if err := SetViewer(ctx, replay, Viewer{Person: "alice", Sees: []string{"CORE"}, Open: true}); err != nil {
		t.Fatalf("set the replay's viewer: %v", err)
	}

	after := make([][][]string, 0, len(searchWriteBatchSteps))
	for i, step := range searchWriteBatchSteps {
		if !step.owner {
			searchWriteBatchExec(t, replay, "assume request role", `set local role dispatch_app`)
		}
		tag, err := replay.Exec(ctx, step.sql)
		if err != nil {
			t.Fatalf("%s, %s: %v", phase, step.name, err)
		}
		if tag.RowsAffected() != step.rows {
			t.Fatalf("%s, %s: wrote %d rows, want %d", phase, step.name, tag.RowsAffected(), step.rows)
		}
		searchWriteBatchExec(t, replay, "restore owner for the snapshot", `reset role`)

		state := make([][]string, 0, len(searchWriteBatchTables))
		for j, table := range searchWriteBatchTables {
			rows := searchWriteBatchRows(t, replay, table, xid)
			if before != nil && !slices.Equal(rows, before[i][j]) {
				t.Fatalf("%s, %s: %s rows\n got %q\nwant %q", phase, step.name, table, rows, before[i][j])
			}
			state = append(state, rows)
		}
		if step.check != "" {
			var present bool
			if err := replay.QueryRow(ctx, step.check).Scan(&present); err != nil || !present {
				t.Fatalf("%s, %s: expected fixture state is present=%t (%v)", phase, step.name, present, err)
			}
		}
		after = append(after, state)
	}
	if err := replay.Rollback(ctx); err != nil {
		t.Fatalf("roll back %s replay: %v", phase, err)
	}
	return after
}

func searchWriteBatchRows(t *testing.T, tx pgx.Tx, table, replayXID string) []string {
	t.Helper()
	expression := "to_jsonb(r)"
	var args []any
	switch table {
	case "search_coverage_issues":
		// The third and fifth input fields are the embedding and spec xmin. Replace only IDs
		// that equal this replay's own xmin so missing or foreign IDs and all other bytes are compared.
		expression += ` || jsonb_build_object('inputs', regexp_replace(regexp_replace(r.inputs,
			'^(([^:]*:){2})' || $1 || ':', '\1<replay>:'), '^(([^:]*:){4})' || $1 || ':', '\1<replay>:'))`
		args = append(args, replayXID)
	case "meaning_vectors_owner_repairs":
		// queued_at uses the wall clock. Only times between the transaction start and
		// snapshot can have been written by this replay.
		expression += ` || jsonb_build_object('queued_at', case
			when r.queued_at between now() and statement_timestamp() then '<replay wall time>' else r.queued_at::text end)`
	}
	query := `select (` + expression + `)::text as stored from ` + pgx.Identifier{"public", table}.Sanitize() + ` r order by stored`
	rows, err := tx.Query(t.Context(), query, args...)
	if err != nil {
		t.Fatalf("read %s: %v", table, err)
	}
	stored, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("scan %s: %v", table, err)
	}
	return stored
}

func searchWriteBatchExec(t *testing.T, tx pgx.Tx, what, sql string) {
	t.Helper()
	if _, err := tx.Exec(t.Context(), sql); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}
