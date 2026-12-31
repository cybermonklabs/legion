package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	upkeepSwitchFunctionsVersion = 20261230232000
	upkeepSwitchFunctionsFile    = "20261230232000_search_upkeep_switch_functions"
)

func TestTheSwitchRecordFollowsTheActivationTheFunctionsFind(t *testing.T) {
	t.Parallel()
	requireSwitchRecordAfter(t, upkeepSwitchFunctionsVersion, []switchMigrationCase{
		{name: "active", before: []string{activateUpkeep}, switched: "true"},
		{name: "turned off since", before: []string{activateUpkeep, registerOlderProcess}, switched: "true"},
		{name: "turned off since and an activation open across them", before: []string{activateUpkeep, registerOlderProcess},
			activationOpen: true, switched: "true"},
	})
}

const switchFixture = `
	insert into issues (key, project_key, number, title, created_by, rank)
		values ('SWIT-1', 'SWIT', 1, 'The kept issue', '{"kind":"user","id":"alice"}', 'U1');
	insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ('7c1e8a52-3f4b-4d6e-9a0b-1c2d3e4f5a6b', 'SWIT-1', 'SWIT', 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}');
	insert into artifact_versions (artifact_id, number, markdown, authors)
		values ('7c1e8a52-3f4b-4d6e-9a0b-1c2d3e4f5a6b', 1, 'The first spec.', '[]');
	insert into architecture_sources (project_key, id, repo, branch, installation_id, created_by)
		values ('SWIT', 1, 'live/arch', 'main', 1, '{"kind":"system","id":"test"}');
	insert into architecture_snapshots (id, project_key, commit, files) values (906, 'SWIT', 'c1', '{}');
	insert into components (project_key, id, title, prose, snapshot_id, source_id) values ('SWIT', 'kept', 'kept', '', 906, 1);
	insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, commit_sha, verdict, actor)
		values ('SWIT-1', 'SWIT-1', '7c1e8a52-3f4b-4d6e-9a0b-1c2d3e4f5a6b', 'k1', 1, 'digest', 'tester', repeat('a', 40), 'pass', '{"kind":"user","id":"alice"}');
	insert into handoffs (issue_key, phase, version, body, author) values ('SWIT-1', 'implement', 1, '{}', '{"kind":"user","id":"alice"}');
	insert into embeddings (kind, id, text_snapshot, content_hash) values ('document_block', 'switch#kept', 'A kept window', 'kept')`

const (
	switchIssueWrite = `insert into issues (key, project_key, number, title, created_by, rank)
		values ('SWIT-2', 'SWIT', 2, 'A second issue', '{"kind":"user","id":"alice"}', 'U2')`
	switchVersionWrite = `insert into artifact_versions (artifact_id, number, markdown, authors)
		values ('7c1e8a52-3f4b-4d6e-9a0b-1c2d3e4f5a6b', 2, 'The second spec.', '[]')`
)

var olderTriggerWrites = map[string]struct{ writes, statement string }{
	"issues_embeddings_enqueue":                  {"embeddings", switchIssueWrite},
	"artifact_versions_issue_embeddings_enqueue": {"embeddings", switchVersionWrite},

	"search_coverage_issues_rows":            {"search_coverage_issues", switchIssueWrite},
	"search_coverage_artifacts_rows":         {"search_coverage_issues", `update artifacts set is_primary = false`},
	"search_coverage_artifact_versions_rows": {"search_coverage_issues", switchVersionWrite},
	"search_coverage_issues_truncate":        {"search_coverage_issues", `truncate issues cascade`},
	"search_coverage_artifacts_truncate":     {"search_coverage_issues", `truncate artifacts cascade`},

	"search_coverage_issue_classes": {"search_coverage_deltas", `insert into search_coverage_issues
		(key, has_text, matched, model, dead, waited_since, inputs) values ('SWIT-9', true, false, '', false, now(), '')`},
	"search_coverage_artifact_versions_insert":   {"search_coverage_deltas", switchVersionWrite},
	"search_coverage_artifact_versions_delete":   {"search_coverage_deltas", `delete from artifact_versions`},
	"search_coverage_artifact_versions_truncate": {"search_coverage_deltas", `truncate artifact_versions cascade`},
	"search_coverage_embeddings_insert": {"search_coverage_deltas", `insert into embeddings (kind, id, text_snapshot, content_hash)
		values ('document_block', 'switch#new', 'A new window', 'new')`},
	"search_coverage_embeddings_update":   {"search_coverage_deltas", `update embeddings set dead = true where kind = 'document_block'`},
	"search_coverage_embeddings_delete":   {"search_coverage_deltas", `delete from embeddings where kind = 'document_block'`},
	"search_coverage_embeddings_truncate": {"search_coverage_deltas", `truncate embeddings`},
	"search_coverage_components_insert": {"search_coverage_deltas", `insert into components (project_key, id, title, prose, snapshot_id, source_id)
		values ('SWIT', 'new', 'new', '', 906, 1)`},
	"search_coverage_components_delete":   {"search_coverage_deltas", `delete from components`},
	"search_coverage_components_truncate": {"search_coverage_deltas", `truncate components cascade`},
	"search_coverage_check_results_insert": {"search_coverage_deltas", `insert into check_results (issue_key, check_issue_key, check_artifact_id,
		check_block_id, check_version, check_sha256, role, commit_sha, verdict, actor) values ('SWIT-1', 'SWIT-1',
		'7c1e8a52-3f4b-4d6e-9a0b-1c2d3e4f5a6b', 'k2', 1, 'digest', 'tester', repeat('b', 40), 'pass', '{"kind":"user","id":"alice"}')`},
	"search_coverage_check_results_delete":   {"search_coverage_deltas", `delete from check_results`},
	"search_coverage_check_results_truncate": {"search_coverage_deltas", `truncate check_results cascade`},
	"search_coverage_handoffs_insert": {"search_coverage_deltas", `insert into handoffs (issue_key, phase, version, body, author)
		values ('SWIT-1', 'implement', 2, '{}', '{"kind":"user","id":"alice"}')`},
	"search_coverage_handoffs_delete":   {"search_coverage_deltas", `delete from handoffs`},
	"search_coverage_handoffs_truncate": {"search_coverage_deltas", `truncate handoffs cascade`},

	"server_processes_search_upkeep_off": {"search_upkeep_state", registerOlderProcess},
}

// Each trigger stands alone among the kept ones, so another one's write cannot hide its own.
func TestEachKeptTriggerWritesUntilTheSwitchAndNothingAfterIt(t *testing.T) {
	t.Parallel()
	store := openMigratedTestStore(t, upkeepSwitchFunctionsVersion)
	seedSwitchProject(t, store)
	switchExec(t, store.Pool, switchFixture)
	for _, trigger := range keptTriggers() {
		for _, switched := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, switched=%t", trigger.name, switched), func(t *testing.T) {
				older, ok := olderTriggerWrites[trigger.name]
				if !ok {
					t.Fatalf("olderTriggerWrites has no write that fires %s on %s", trigger.name, trigger.table)
				}
				ctx := context.Background()
				tx, err := store.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(ctx)
				if switched {
					switchExec(t, tx, activateUpkeep)
				}
				for _, other := range keptTriggers() {
					if other.name != trigger.name {
						switchExec(t, tx, "alter table "+other.table+" disable trigger "+other.name)
					}
				}
				rows := func() string {
					t.Helper()
					var text string
					if err := tx.QueryRow(ctx, `select coalesce(jsonb_agg(to_jsonb(r) order by to_jsonb(r)::text), '[]')::text from `+older.writes+` r`).Scan(&text); err != nil {
						t.Fatalf("read %s: %v", older.writes, err)
					}
					return text
				}
				before := rows()
				switchExec(t, tx, older.statement)
				if wrote := rows() != before; wrote == switched {
					t.Errorf("%s wrote %s: %t, want %t", trigger.function, older.writes, wrote, !switched)
				}
			})
		}
	}
}

func TestAWindowWriteRestoresStoredTextAndIncomingBlocksOnceSwitched(t *testing.T) {
	t.Parallel()
	store := openMigratedTestStore(t, upkeepSwitchFunctionsVersion)
	requireWindowRestoration(t, store, func() {
		switchExec(t, store.Pool, activateUpkeep)
		requireSwitchText(t, store.Pool, "the compatibility probe after the permanent switch", "false", keptTriggersStand)
	})
}

const switchTexts = `select coalesce(string_agg(shape || ' ' || kind || ': ' || text_snapshot, '; ' order by shape, kind, text_snapshot), '') from (
	select 'embeddings' as shape, kind, text_snapshot from embeddings
	union all select 'queue', kind, text_snapshot from embedding_queue) t`

func TestAWriteOpenAcrossTheFunctionsAndTheSwitchKeepsItsText(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, upkeepSwitchedVersion)
	seedSwitchProject(t, store)
	writer := beginSwitchTx(t, store)
	insertSwitchIssue(t, writer, 1, "First title")
	enqueueSwitchWindows(t, writer, switchWindow{"w", "First window", []string{"w"}})
	const bothShapes = "embeddings document_block: First window; embeddings issue: First title; queue document_block: First window"
	requireSwitchText(t, writer, "the texts written before the functions", bothShapes, switchTexts)

	if err := store.migrate(ctx, migrationsThrough(t, upkeepSwitchFunctionsVersion)); err != nil {
		t.Fatalf("migrate past an open write of an issue and a window: %v", err)
	}
	switchExec(t, store.Pool, activateUpkeep)
	requireSwitchText(t, writer, "the texts that wait at the switch", bothShapes, switchTexts)

	switchExec(t, writer, `update issues set title = 'Second title' where key = 'SWIT-1'`)
	enqueueSwitchWindows(t, writer, switchWindow{"w", "Second window", []string{"w"}})
	if err := writer.Commit(ctx); err != nil {
		t.Fatalf("commit the open write: %v", err)
	}
	requireSwitchText(t, store.Pool, "the texts after the switch",
		"embeddings document_block: First window; embeddings issue: First title; queue document_block: Second window", switchTexts)
	requireSwitchText(t, store.Pool, "the newest mark of the issue's text", "Second title",
		`select title from search_upkeep_marks where source = 'issue_text' and key = 'SWIT-1' order by id desc limit 1`)
}

func TestNoResetOfTheActivationBringsTheOlderUpkeepBack(t *testing.T) {
	t.Parallel()
	store := openMigratedTestStore(t, upkeepSwitchFunctionsVersion)
	seedSwitchProject(t, store)
	insertSwitchIssue(t, store.Pool, 1, "Unswitched title")
	switchExec(t, store.Pool, activateUpkeep)
	enqueueSwitchWindows(t, store.Pool, switchWindow{"waits", "A waiting window", []string{"waits"}})
	const record = `select xmin::text from search_upkeep_switched`
	recorded := readText(t, store, record)
	const reset = "marking=true active=false older_seen=false"
	for _, step := range []struct{ name, statement, state string }{
		{"an older registration", registerOlderProcess, "marking=true active=true older_seen=false"},
		{"a reset", `update search_upkeep_state set marking = true, holder = null, activated_at = null, ages_filled_at = null, ages_cursor = null where id`, reset},
		{"an older registration after the reset", registerOlderProcess, reset},
		{"a new state row", `delete from search_upkeep_state; insert into search_upkeep_state default values`, reset},
		{"a second activation", activateUpkeep, "marking=true active=true older_seen=false"},
	} {
		switchExec(t, store.Pool, step.statement)
		title := "Switched title after " + step.name
		window := "Written after " + step.name
		switchExec(t, store.Pool, `update issues set title = $1 where key = 'SWIT-1'`, title)
		enqueueSwitchWindows(t, store.Pool, switchWindow{"written", window, []string{"written"}})
		requireSwitchText(t, store.Pool, "the state after "+step.name, step.state, upkeepSwitchState)
		requireSwitchText(t, store.Pool, "the switch record's version after "+step.name, recorded, record)
		requireSwitchText(t, store.Pool, "whether the kept triggers stand after "+step.name, "false", keptTriggersStand)
		requireSwitchText(t, store.Pool, "the texts after "+step.name,
			"embeddings issue: Unswitched title; queue document_block: A waiting window; queue document_block: "+window, switchTexts)
		requireSwitchText(t, store.Pool, "the newest mark of the issue's text after "+step.name, title,
			`select title from search_upkeep_marks where source = 'issue_text' and key = 'SWIT-1' order by id desc limit 1`)
	}
}

func TestAnOlderRegistrationThatWaitedForTheActivationLeavesItOn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, upkeepSwitchFunctionsVersion)
	activation := beginSwitchTx(t, store)
	switchExec(t, activation, activateUpkeep)
	older, pid := singleConnection(t, store)
	registered := make(chan error, 1)
	go func() {
		_, err := older.Pool.Exec(ctx, registerOlderProcess)
		registered <- err
	}()
	if err, early := awaitBlockedBy(t, store, activation.Conn().PgConn().PID(), pid, registered); early {
		t.Fatalf("the older registration did not wait for the open activation: %v", err)
	}
	if err := activation.Commit(ctx); err != nil {
		t.Fatalf("commit the activation: %v", err)
	}
	if err := testwait.Receive(t, "the older registration to end", registered); err != nil {
		t.Fatalf("register the older process: %v", err)
	}
	requireSwitchText(t, store.Pool, "the state after both", "marking=true active=true older_seen=false", upkeepSwitchState)
}

func TestTheSwitchDownFilesUndoEachMigrationInTurnBeforeTheSwitch(t *testing.T) {
	t.Parallel()
	store := openMigratedTestStore(t, upkeepSwitchFunctionsVersion)
	seedSwitchProject(t, store)
	preparedWriter := readText(t, store, `select pg_get_functiondef('public.embedding_windows_enqueue(text,text,jsonb)'::regprocedure)`)
	requireSwitchDownRefused(t, upkeepSwitchedFile, runDownScript(t, store, upkeepSwitchedFile, psqlStops))
	insertSwitchIssue(t, store.Pool, 1, "Written after the refused down file")
	for _, file := range []string{upkeepSwitchFunctionsFile, upkeepSwitchedFile} {
		if err := runDownScript(t, store, file, psqlStops); err != nil {
			t.Fatalf("%s.down.sql before the switch: %v", file, err)
		}
		if file == upkeepSwitchFunctionsFile {
			requireSwitchText(t, store.Pool, "the window writer after the functions down file",
				preparedWriter, `select pg_get_functiondef('public.embedding_windows_enqueue(text,text,jsonb)'::regprocedure)`)
		}
	}
	if tableExists(t, store, "search_upkeep_switched") {
		t.Error("search_upkeep_switched outlived its down file")
	}
	insertSwitchIssue(t, store.Pool, 2, "Written after both down files")
	requireSwitchText(t, store.Pool, "the older shape after both down files", "Written after both down files",
		`select text_snapshot from embeddings where kind = 'issue' and id = 'SWIT-2'`)
	if err := store.migrate(context.Background(), migrationsThrough(t, upkeepSwitchFunctionsVersion)); err != nil {
		t.Fatalf("apply both migrations again: %v", err)
	}
	requireSwitchText(t, store.Pool, "whether the kept triggers stand once applied again", "true", keptTriggersStand)
}

func TestTheSwitchFunctionsDownFileChangesNothingOnceSwitched(t *testing.T) {
	t.Parallel()
	requireSwitchDownChangesNothing(t, upkeepSwitchFunctionsFile, upkeepSwitchFunctionsVersion)
}

func TestTheSwitchFunctionsDownFileLetsAnOpenActivationCommitAndRefuses(t *testing.T) {
	t.Parallel()
	requireSwitchDownRefusedAfterOpenActivation(t, upkeepSwitchFunctionsFile, upkeepSwitchFunctionsVersion)
}

func TestPreparedWindowInvocationCrossesTheSwitchFunctionsBeforeItsProbe(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, upkeepSwitchedVersion)
	seedSwitchProject(t, store)
	insertSwitchIssue(t, store.Pool, 1, "Window owner")
	switchExec(t, store.Pool, `insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ($1, 'SWIT-1', 'SWIT', 'windows', 'windows.md', 'doc', true, '{"kind":"user","id":"alice"}')`, switchWindowOwner)
	first := []switchWindow{
		{"returned", "The stored text", []string{"returned", "second"}},
		{"covers", "The stored text", []string{"covers", "second"}},
		{"unchanged", "The stored text", []string{"unchanged", "second"}},
		{"waiting", "The stored text", []string{"waiting", "second"}},
	}
	enqueueSwitchWindows(t, store.Pool, first...)
	switchExec(t, store.Pool, `update embeddings set embedding = array_fill(1::real, array[1536])::vector,
		embedded_hash = content_hash, model = 'test-model' where kind = 'document_block'`)
	switchExec(t, store.Pool, `delete from embedding_queue`)
	enqueueSwitchWindows(t, store.Pool,
		switchWindow{"returned", "The edited text", []string{"returned", "second"}},
		switchWindow{"waiting", "The edited text", []string{"waiting", "second"}})
	switchExec(t, store.Pool, `update embeddings set pending_since = '2025-01-01T00:00:00Z'
		where kind = 'document_block'`)
	switchExec(t, store.Pool, `update embeddings set project_key = null
		where kind = 'document_block' and id = $1 || '#returned'`, switchWindowOwner)
	switchExec(t, store.Pool, `update embedding_queue set attempt_count = 2, confirmed_failures = 1,
		next_attempt_at = '2025-01-03T00:00:00Z', pending_since = '2025-01-02T00:00:00Z'`)
	switchExec(t, store.Pool, activateUpkeep)
	requireSwitchText(t, store.Pool, "the permanent record before the functions swap", "true", upkeepSwitched)
	requireSwitchText(t, store.Pool, "the legacy probe before the functions swap", "true", keptTriggersStand)
	requireSwitchText(t, store.Pool, "the unswitched edit whose stored vector still holds the first text", "The edited text true",
		`select text_snapshot || ' ' || (embedded_hash <> content_hash) from embeddings
		 where kind = 'document_block' and id = $1 || '#returned'`, switchWindowOwner)
	switchExec(t, store.Pool, `delete from search_upkeep_marks`)
	const versions = `select string_agg(id || ' ' || ctid || ' ' || xmin, '; ' order by id)
		from embeddings where kind = 'document_block' and split_part(id, '#', 2) in ('unchanged', 'waiting')`
	unchangedVersions := readText(t, store, versions)
	const writerDefinition = `select pg_get_functiondef('public.embedding_windows_enqueue(text,text,jsonb)'::regprocedure)`
	preparedWriter := readText(t, store, writerDefinition)
	last := []switchWindow{
		{"returned", "The stored text", []string{"returned", "incoming"}},
		{"covers", "The stored text", []string{"covers", "incoming"}},
		{"unchanged", "The stored text", []string{"unchanged", "second"}},
		{"waiting", "The edited text", []string{"waiting", "incoming"}},
	}
	encoded, err := json.Marshal(last)
	if err != nil {
		t.Fatal(err)
	}
	calling, pid := singleConnection(t, store)
	holder := beginSwitchTx(t, store)
	switchExec(t, holder, `select public.search_upkeep_touch_slots(array[public.search_upkeep_slot('document_block', $1)])`, switchWindowOwner)
	written := make(chan error, 1)
	go func() {
		_, err := calling.Pool.Exec(ctx, `select public.embedding_windows_enqueue('document_block', $1, $2::jsonb)`,
			switchWindowOwner, string(encoded))
		written <- err
	}()
	if err, early := awaitBlockedBy(t, store, holder.Conn().PgConn().PID(), pid, written); early {
		t.Fatalf("the window invocation did not wait inside its slot lock before the probe: %v", err)
	}
	requireSwitchText(t, store.Pool, "the issues lock taken inside the waiting window invocation", "true",
		`select exists (select from pg_locks where pid = $1 and relation = 'public.issues'::regclass
		 and mode = 'AccessShareLock' and granted)::text`, int32(pid))
	if err := store.migrate(ctx, migrationsThrough(t, upkeepSwitchFunctionsVersion)); err != nil {
		t.Fatalf("commit the functions swap while the window invocation waits before its probe: %v", err)
	}
	requireSwitchText(t, store.Pool, "the window writer retained by the functions swap", preparedWriter, writerDefinition)
	requireSwitchText(t, store.Pool, "the probe after the functions swap committed", "false", keptTriggersStand)
	if err, early := awaitBlockedBy(t, store, holder.Conn().PgConn().PID(), pid, written); early {
		t.Fatalf("the window invocation ended before its slot lock was released: %v", err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("release the window invocation's slot: %v", err)
	}
	if err := testwait.Receive(t, "the window invocation across the functions swap to end", written); err != nil {
		t.Fatalf("write the windows after the probe swap: %v", err)
	}
	requireSwitchText(t, store.Pool, "the returned stored text, hash, covers, project and ages",
		"covers true true true; returned true true true; unchanged true true true; waiting true true true",
		`select string_agg(split_part(id, '#', 2) || ' '
			|| (text_snapshot = case when id = $1 || '#waiting' then 'The edited text' else 'The stored text' end
			    and content_hash = encode(sha256(convert_to(text_snapshot, 'UTF8')), 'hex')
			    and embedding is not null and model = 'test-model'
			    and (embedded_hash = content_hash) = (id <> $1 || '#waiting')) || ' '
			|| (project_key = 'SWIT' and covers = case split_part(id, '#', 2)
				when 'returned' then array['returned', 'incoming'] when 'covers' then array['covers', 'incoming']
				when 'unchanged' then array['unchanged', 'second'] else array['waiting', 'second'] end) || ' '
			|| case when id = $1 || '#returned' then (pending_since <> '2025-01-01T00:00:00Z')
				else (pending_since = '2025-01-01T00:00:00Z') end, '; ' order by id)
		 from embeddings where kind = 'document_block'`, switchWindowOwner)
	requireSwitchText(t, store.Pool, "the vector versions of windows whose vector data did not change", unchangedVersions, versions)
	requireSwitchText(t, store.Pool, "the settled queue and the same-text window's covers, retries and age",
		"waiting The edited text waiting,incoming attempts=2 failures=1 retry_kept=true since_kept=true",
		`select coalesce(string_agg(split_part(id, '#', 2) || ' ' || text_snapshot || ' ' || array_to_string(covers, ',')
			|| ' attempts=' || attempt_count || ' failures=' || confirmed_failures
			|| ' retry_kept=' || (next_attempt_at = '2025-01-03T00:00:00Z')
			|| ' since_kept=' || (pending_since = '2025-01-02T00:00:00Z'), '; ' order by id), '')
		 from embedding_queue`)
	requireSwitchText(t, store.Pool, "the queue settlement's window marks", `["", false, false] -1; ["test-model", true, false] 1`,
		`select coalesce(string_agg(key || ' ' || items, '; ' order by key), '') from (
			select key, sum(items) as items from search_upkeep_marks where source = 'window' group by key having sum(items) <> 0) m`)
	const allVersions = `select string_agg(id || ' ' || ctid || ' ' || xmin, '; ' order by id)
		from embeddings where kind = 'document_block'`
	settledVersions := readText(t, store, allVersions)
	enqueueSwitchWindows(t, store.Pool, last...)
	requireSwitchText(t, store.Pool, "the vector versions after the same windows are written again", settledVersions, allVersions)
}

func TestScratchTheSwitchFunctionsApplyBehindLaterMigrations(t *testing.T) {
	t.Parallel()
	const all = 99991231235959
	const bodies = `select count(*) || ' ' || md5(string_agg(pg_get_functiondef(p.oid), '' order by p.oid::regprocedure::text))
		from pg_proc p where p.pronamespace = 'public'::regnamespace and p.prokind = 'f'
		and (p.proname like 'search\_%' or p.proname like 'embedding%')`
	late := openEmptyTestStore(t)
	without := migrationsThrough(t, all)
	for name := range without {
		if strings.Contains(name, "20261230232000_") {
			delete(without, name)
		}
	}
	if err := late.migrate(t.Context(), without); err != nil {
		t.Fatal(err)
	}
	switchExec(t, late.Pool, activateUpkeep)
	requireSwitchText(t, late.Pool, "the later versions stand without this one", "13 later, this one false",
		`select count(*) filter (where version > 20261230232000) || ' later, this one ' || bool_or(version = 20261230232000) from schema_migrations`)
	requireSwitchText(t, late.Pool, "the older triggers before", "true", keptTriggersStand)
	if err := late.migrate(t.Context(), migrationsThrough(t, all)); err != nil {
		t.Fatal(err)
	}
	requireSwitchText(t, late.Pool, "this version after", "true", `select bool_or(version = 20261230232000)::text from schema_migrations`)
	requireSwitchText(t, late.Pool, "the older triggers after", "false", keptTriggersStand)
	requireSwitchText(t, late.Pool, "the bodies against a database migrated in order", readText(t, openTestStore(t), bodies), bodies)
}

func TestScratchAFirstActivationOpenAcrossTheFunctionsKeepsTheTexts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, upkeepSwitchedVersion)
	seedSwitchProject(t, store)
	insertSwitchIssue(t, store.Pool, 1, "First title")
	enqueueSwitchWindows(t, store.Pool, switchWindow{"w", "First window", []string{"w"}})
	const waiting = "embeddings document_block: First window; embeddings issue: First title; queue document_block: First window"
	requireSwitchText(t, store.Pool, "the switch before", "false", upkeepSwitched)
	requireSwitchText(t, store.Pool, "the texts before", waiting, switchTexts)
	activation := beginSwitchTx(t, store)
	switchExec(t, activation, activateUpkeep)
	migrated := make(chan error, 1)
	go func() { migrated <- store.migrate(ctx, migrationsThrough(t, upkeepSwitchFunctionsVersion)) }()
	waitForQueuedLock(t, store, migrationLockKey, "search_upkeep_state", "ShareRowExclusiveLock")
	requireSwitchText(t, store.Pool, "the switch while the activation is open", "false", upkeepSwitched)
	if err := activation.Commit(ctx); err != nil {
		t.Fatalf("commit the first activation: %v", err)
	}
	if err := testwait.Receive(t, "the migration to end", migrated); err != nil {
		t.Fatalf("migrate past an open first activation: %v", err)
	}
	requireSwitchText(t, store.Pool, "the switch after", "true", upkeepSwitched)
	requireSwitchText(t, store.Pool, "whether the kept triggers stand", "false", keptTriggersStand)
	requireSwitchText(t, store.Pool, "the texts after", waiting, switchTexts)
	switchExec(t, store.Pool, `update issues set title = 'Second title' where key = 'SWIT-1'`)
	enqueueSwitchWindows(t, store.Pool, switchWindow{"w", "Second window", []string{"w"}})
	requireSwitchText(t, store.Pool, "the texts written afterwards",
		"embeddings document_block: First window; embeddings issue: First title; queue document_block: Second window", switchTexts)
	requireSwitchText(t, store.Pool, "the newest mark of the issue's text", "Second title",
		`select title from search_upkeep_marks where source = 'issue_text' and key = 'SWIT-1' order by id desc limit 1`)
}
