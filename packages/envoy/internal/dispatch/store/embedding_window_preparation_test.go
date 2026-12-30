package store

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
)

const (
	windowPreparationVersion            = 20261230234000
	windowPreparationFile               = "20261230234000_embedding_window_restore"
	switchWindowOwner                   = "53cc19b4-269c-44a7-8bdf-5a21908c1db5"
	windowPreparationObjectsAndVersions = `select concat_ws(E'\n', to_regclass('public.search_upkeep_switched')::text,
		(select string_agg(version::text, ',' order by version) from schema_migrations where version >= 20261230234000),
		(select string_agg(tgname::text || ' ' || pg_get_triggerdef(oid), E'\n' order by tgname)
		 from pg_trigger where tgrelid = 'search_upkeep_state'::regclass and not tgisinternal),
		(select string_agg(oid::regprocedure::text || ' ' || pg_get_functiondef(oid), E'\n' order by oid::regprocedure::text)
		 from pg_proc where pronamespace = 'public'::regnamespace and prokind = 'f'))`
)

type switchWindow struct {
	Suffix string   `json:"suffix"`
	Text   string   `json:"text"`
	Covers []string `json:"covers"`
}

func enqueueSwitchWindows(t *testing.T, q switchQuerier, windows ...switchWindow) {
	t.Helper()
	encoded, err := json.Marshal(windows)
	if err != nil {
		t.Fatal(err)
	}
	switchExec(t, q, `select public.embedding_windows_enqueue('document_block', $1, $2::jsonb)`, switchWindowOwner, string(encoded))
}

func TestPreparedWindowWriteRestoresStoredTextAndIncomingBlocksWithoutLegacyTrigger(t *testing.T) {
	t.Parallel()
	store := openMigratedTestStore(t, windowPreparationVersion)
	requireWindowRestoration(t, store, func() {
		switchExec(t, store.Pool, activateUpkeep)
		switchExec(t, store.Pool, `drop trigger issues_embeddings_enqueue on issues`)
		requireSwitchText(t, store.Pool, "the unchanged compatibility probe without the legacy trigger", "false", keptTriggersStand)
	})
}

func requireWindowRestoration(t *testing.T, store *Store, stopLegacy func()) {
	t.Helper()
	ctx := context.Background()
	const (
		storedText, editedText = "The stored text", "The edited text"
		editedUnswitched       = iota
		editedSwitched
	)
	windows := []struct {
		suffix         string
		edited         int
		waits          bool
		newBlock       bool
		vectorVersions int
	}{
		{suffix: "returned", edited: editedUnswitched, newBlock: true, vectorVersions: 1},
		{suffix: "queue-returned", edited: editedSwitched},
		{suffix: "queue-returned-new-block", edited: editedSwitched, newBlock: true, vectorVersions: 1},
		{suffix: "new-block", newBlock: true, vectorVersions: 1},
		{suffix: "unchanged"},
		{suffix: "waiting", edited: editedSwitched, waits: true, newBlock: true},
	}
	var first, unswitchedEdits, switchedEdits, last []switchWindow
	for _, w := range windows {
		covers := []string{w.suffix, "second"}
		first = append(first, switchWindow{w.suffix, storedText, covers})
		switch edit := (switchWindow{w.suffix, editedText, covers}); w.edited {
		case editedUnswitched:
			unswitchedEdits = append(unswitchedEdits, edit)
		case editedSwitched:
			switchedEdits = append(switchedEdits, edit)
		}
		final := switchWindow{w.suffix, storedText, covers}
		if w.waits {
			final.Text = editedText
		}
		if w.newBlock {
			final.Covers = []string{w.suffix, "incoming"}
		}
		last = append(last, final)
	}
	enqueueSwitchWindows(t, store.Pool, first...)
	switchExec(t, store.Pool, `update embeddings set embedding = array_fill(1::real, array[1536])::vector, embedded_hash = content_hash, model = 'test-model'`)
	switchExec(t, store.Pool, `delete from embedding_queue`)
	enqueueSwitchWindows(t, store.Pool, unswitchedEdits...)
	switchExec(t, store.Pool, `update embeddings set pending_since = '2025-01-01T00:00:00Z'`)
	stopLegacy()
	enqueueSwitchWindows(t, store.Pool, switchedEdits...)
	requireSwitchText(t, store.Pool, "the windows whose vector row names the edited text", "returned",
		`select coalesce(string_agg(split_part(id, '#', 2), ',' order by id), '') from embeddings where text_snapshot = $1`, editedText)
	switchExec(t, store.Pool, `update embedding_queue set attempt_count = 2, pending_since = '2025-01-02T00:00:00Z'`)
	switchExec(t, store.Pool, `delete from search_upkeep_marks`)
	switchExec(t, store.Pool, `
		create table test_vector_versions (id text);
		create function test_record_vector_version() returns trigger language plpgsql as $$
		begin
			insert into test_vector_versions values (new.id);
			return null;
		end $$;
		create trigger test_vector_version after update on embeddings
			for each row execute function test_record_vector_version()`)

	type vectorRow struct {
		text                          string
		covers                        []string
		holdsText, sinceKept, waiting bool
		version                       string
		versions                      int
	}
	read := func(suffix string) vectorRow {
		t.Helper()
		var row vectorRow
		if err := store.Pool.QueryRow(ctx, `
			select e.text_snapshot, e.covers, e.embedding is not null and e.embedded_hash = e.content_hash,
			       e.pending_since = '2025-01-01T00:00:00Z',
			       exists (select from embedding_queue q where (q.kind, q.id) = (e.kind, e.id)),
			       e.ctid::text || ' ' || e.xmin::text, (select count(*) from test_vector_versions v where v.id = e.id)
			from embeddings e where e.kind = 'document_block' and e.id = $1`, switchWindowOwner+"#"+suffix).
			Scan(&row.text, &row.covers, &row.holdsText, &row.sinceKept, &row.waiting, &row.version, &row.versions); err != nil {
			t.Fatalf("read the vector row of %s: %v", suffix, err)
		}
		return row
	}
	before := map[string]vectorRow{}
	for _, w := range windows {
		before[w.suffix] = read(w.suffix)
	}
	enqueueSwitchWindows(t, store.Pool, last...)
	for i, w := range windows {
		got, covers := read(w.suffix), last[i].Covers
		if w.waits {
			covers = first[i].Covers
		}
		if got.text != storedText || !got.holdsText || !slices.Equal(got.covers, covers) || got.waiting != w.waits {
			t.Errorf("%s: vector row %+v, want the stored text under its hash, covers %v and waiting %t", w.suffix, got, covers, w.waits)
		}
		if textMoved := w.edited == editedUnswitched; got.sinceKept == textMoved {
			t.Errorf("%s: pending_since kept is %t, want it to move only with the row's text", w.suffix, got.sinceKept)
		}
		if got.versions != w.vectorVersions || (got.version != before[w.suffix].version) != (w.vectorVersions > 0) {
			t.Errorf("%s: %d new vector row versions, ctid and xmin %s then %s; want %d", w.suffix, got.versions, before[w.suffix].version, got.version, w.vectorVersions)
		}
	}
	requireSwitchText(t, store.Pool, "the queue", editedText+" waiting,incoming attempts=2 since_kept=true",
		`select coalesce(string_agg(text_snapshot || ' ' || array_to_string(covers, ',') || ' attempts=' || attempt_count
			|| ' since_kept=' || (pending_since = '2025-01-02T00:00:00Z'), '; ' order by id), '') from embedding_queue`)
	requireSwitchText(t, store.Pool, "the window marks", `["", false, false] -3; ["test-model", true, false] 3`,
		`select coalesce(string_agg(key || ' ' || items, '; ' order by key), '') from (
			select key, sum(items) as items from search_upkeep_marks where source = 'window' group by key having sum(items) <> 0) m`)
	requireSwitchText(t, store.Pool, "the window ages that differ from their vector rows", "0", `
		select count(*)::text from (
			select kind, id, pending_since from embeddings e
			where not exists (select from embedding_queue q where (q.kind, q.id) = (e.kind, e.id))
		) s full join search_upkeep_window_ages a using (kind, id)
		where s.pending_since is distinct from a.written_at`)
}

func TestPreparedWindowWriteKeepsIncomingBlocksAndRetriesWithTheLegacyProbe(t *testing.T) {
	t.Parallel()
	store := openMigratedTestStore(t, windowPreparationVersion)
	first := []switchWindow{
		{"stored", "The same text", []string{"stored", "second"}},
		{"waiting", "The same text", []string{"waiting", "second"}},
	}
	enqueueSwitchWindows(t, store.Pool, first...)
	switchExec(t, store.Pool, `update embeddings set embedding = array_fill(1::real, array[1536])::vector,
		embedded_hash = content_hash, model = 'test-model' where id = $1 || '#stored'`, switchWindowOwner)
	switchExec(t, store.Pool, `update embeddings set attempt_count = 3, confirmed_failures = 1,
		next_attempt_at = '2025-01-03T00:00:00Z', pending_since = '2025-01-01T00:00:00Z'`)
	switchExec(t, store.Pool, `update embedding_queue set attempt_count = 2, confirmed_failures = 1,
		next_attempt_at = '2025-01-03T00:00:00Z', pending_since = '2025-01-02T00:00:00Z'`)
	last := []switchWindow{
		{"stored", "The same text", []string{"stored", "incoming"}},
		{"waiting", "The same text", []string{"waiting", "incoming"}},
	}
	enqueueSwitchWindows(t, store.Pool, last...)
	requireSwitchText(t, store.Pool, "the compatibility probe before the switch", "true", keptTriggersStand)
	requireSwitchText(t, store.Pool, "the stored window's incoming covers and unchanged retries",
		"stored,incoming attempts=3 failures=1 retry_kept=true since_kept=true matched=true",
		`select array_to_string(covers, ',') || ' attempts=' || attempt_count || ' failures=' || confirmed_failures
			|| ' retry_kept=' || (next_attempt_at = '2025-01-03T00:00:00Z')
			|| ' since_kept=' || (pending_since = '2025-01-01T00:00:00Z')
			|| ' matched=' || (embedding is not null and content_hash = embedded_hash)
		 from embeddings where id = $1 || '#stored'`, switchWindowOwner)
	requireSwitchText(t, store.Pool, "the waiting window's incoming covers and unchanged retries",
		"waiting waiting,incoming attempts=2 failures=1 retry_kept=true since_kept=true",
		`select string_agg(split_part(id, '#', 2) || ' ' || array_to_string(covers, ',')
			|| ' attempts=' || attempt_count || ' failures=' || confirmed_failures
			|| ' retry_kept=' || (next_attempt_at = '2025-01-03T00:00:00Z')
			|| ' since_kept=' || (pending_since = '2025-01-02T00:00:00Z'), '; ' order by id)
		 from embedding_queue`)
	const versions = `select string_agg(id || ' ' || ctid || ' ' || xmin, '; ' order by id) from embeddings`
	settledVersions := readText(t, store, versions)
	const queueVersions = `select string_agg(id || ' ' || ctid || ' ' || xmin, '; ' order by id) from embedding_queue`
	settledQueueVersions := readText(t, store, queueVersions)
	enqueueSwitchWindows(t, store.Pool, last...)
	requireSwitchText(t, store.Pool, "the vector versions after identical legacy writes", settledVersions, versions)
	requireSwitchText(t, store.Pool, "the queue versions after identical legacy writes", settledQueueVersions, queueVersions)
}

func TestWindowPreparationDownWorksWithAnAbsentOrEmptyRecordTable(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		version int
	}{
		{"absent", windowPreparationVersion},
		{"empty", upkeepSwitchedVersion},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store := openMigratedTestStore(t, migrationBefore(t, windowPreparationVersion))
			const writerDefinition = `select pg_get_functiondef('public.embedding_windows_enqueue(text,text,jsonb)'::regprocedure)`
			originalWriter := readText(t, store, writerDefinition)
			if err := store.migrate(context.Background(), migrationsThrough(t, tc.version)); err != nil {
				t.Fatalf("apply window preparation with the record table %s: %v", tc.name, err)
			}
			if readText(t, store, writerDefinition) == originalWriter {
				t.Fatal("window preparation left the original writer installed")
			}
			if err := runDownScript(t, store, windowPreparationFile, psqlStops); err != nil {
				t.Fatalf("undo window preparation with the record table %s: %v", tc.name, err)
			}
			requireSwitchText(t, store.Pool, "the removed preparation version", "0",
				`select count(*)::text from schema_migrations where version = 20261230234000`)
			requireSwitchText(t, store.Pool, "the restored legacy writer's catalog definition", originalWriter, writerDefinition)
			enqueueSwitchWindows(t, store.Pool, switchWindow{"same", "The same text", []string{"same"}})
			requireSwitchText(t, store.Pool, "the restored legacy writer's text", "The same text",
				`select text_snapshot from embeddings where kind = 'document_block'`)
		})
	}
}

func TestWindowPreparationAndRecordDownRestoreFunctionsTriggersRecordTableAndVersions(t *testing.T) {
	t.Parallel()
	store := openMigratedTestStore(t, migrationBefore(t, windowPreparationVersion))
	before := readText(t, store, windowPreparationObjectsAndVersions)
	if err := store.migrate(context.Background(), migrationsThrough(t, upkeepSwitchedVersion)); err != nil {
		t.Fatalf("apply window preparation and the switch record: %v", err)
	}
	for _, file := range []string{upkeepSwitchedFile, windowPreparationFile} {
		if err := runDownScript(t, store, file, psqlStops); err != nil {
			t.Fatalf("undo %s: %v", file, err)
		}
	}
	requireSwitchText(t, store.Pool, "the public functions, state triggers, record table and preparation versions after both down files",
		before, windowPreparationObjectsAndVersions)
}

func TestWindowPreparationDownChangesNothingOnceSwitched(t *testing.T) {
	t.Parallel()
	for _, run := range psqlRuns {
		t.Run(run.name, func(t *testing.T) {
			t.Parallel()
			store := openMigratedTestStore(t, upkeepSwitchedVersion)
			switchExec(t, store.Pool, activateUpkeep)
			before := readText(t, store, windowPreparationObjectsAndVersions)
			requireSwitchDownRefused(t, windowPreparationFile, runDownScript(t, store, windowPreparationFile, run))
			requireSwitchText(t, store.Pool, "the public functions, state triggers, record table and preparation versions after the refused down file",
				before, windowPreparationObjectsAndVersions)
		})
	}
}

func TestWindowPreparationDownLetsAnOpenActivationCommitAndRefuses(t *testing.T) {
	t.Parallel()
	requireSwitchDownRefusedAfterOpenActivation(t, windowPreparationFile, upkeepSwitchedVersion)
}

func TestPreparationDownFilesGiveUpOnAHeldActivationLockAndChangeNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		file string
	}{
		{"writer", windowPreparationFile},
		{"record", upkeepSwitchedFile},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			requireSwitchDownTimesOutDuringOpenActivation(t, tc.file, upkeepSwitchedVersion)
		})
	}
}

func TestWindowMembershipCompletionRejectsUnfinishedPhasesAndOwnerDebt(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, 20261230234200)
	for _, sql := range []string{
		`update embedding_window_membership_repair set completed_at = now() where id`,
		`update embedding_window_membership_repair set seed_kind = 1 where id`,
	} {
		if _, err := database.Pool.Exec(t.Context(), sql); !ReadSQLState(err).Is("23514") {
			t.Fatalf("invalid progress returned %v, want check violation", err)
		}
	}
	switchExec(t, database.Pool, `update embedding_window_membership_repair set writers_drained_at = now(), seed_kind = 4 where id`)
	switchExec(t, database.Pool, `insert into embedding_window_membership_owed (kind, id) values ('comment', gen_random_uuid())`)
	if _, err := database.Pool.Exec(t.Context(), `update embedding_window_membership_repair set completed_at = now() where id`); !ReadSQLState(err).Is("23514") {
		t.Fatalf("completion with owner debt returned %v, want check violation", err)
	}
	switchExec(t, database.Pool, `update embedding_window_membership_owed set reason = 'it cannot be repaired'`)
	switchExec(t, database.Pool, `update embedding_window_membership_repair set completed_at = now() where id`)
	if _, err := database.Pool.Exec(t.Context(), `insert into embedding_window_membership_owed (kind, id) values ('ask', gen_random_uuid())`); !ReadSQLState(err).Is("23514") {
		t.Fatalf("debt after completion returned %v, want check violation", err)
	}
}
