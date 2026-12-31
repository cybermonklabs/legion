package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// openStoredKeysSource answers a source that a server wrote, so its rows hold stored keys. The comment of
// the public project EMP holds the key of PRV, which the copies call private, and the server's fill of
// the comments' keys has begun, as somebody watches it. A person has searched PRV and opened a hit. The
// tables that say how far such work has come, agent_sessions and the list of removed documents hold a
// row each.
func openStoredKeysSource(t *testing.T) *store.Store {
	t.Helper()
	return storetest.OpenFilled(t, storetest.Filled{Key: "loadtest-stored-keys-source", Fill: func(ctx context.Context, database *store.Store) error {
		writeSmallCopySource(t, database, "EMP", 1)
		writeSmallCopySource(t, database, "PRV", 1)
		if t.Failed() {
			return errors.New("the server wrote no source")
		}
		for _, statement := range []string{
			`alter table comments disable trigger zz_row_security_stamp`,
			`update comments set project_key = 'PRV' where issue_key = 'EMP-1'`,
			`alter table comments enable trigger zz_row_security_stamp`,
			`insert into agent_sessions (id) values ('ses-emp')`,
			`insert into session_history_complete (complete_from) values (now())`,
			`insert into session_tuple_marks (session_id) values ('ses-emp')`,
			`insert into question_document_removals (artifact_id) values ('60000000-0000-4000-8000-000000000001')`,
			`insert into key_fills (table_name, started_at) values ('comments', now()) on conflict (table_name) do update set started_at = excluded.started_at`,
			`update key_fill_control set paused = false, go_on = 3, last_repair = 'comments: a row was repaired', watched_until = now() + interval '1 hour', first_started_at = now(),
				size_at_first_start = 7, graph_tuples_paused_at = now(), waits_for = 'a migration', rest_until = now(), rest_by = 'the fill'`,
			`insert into search_records (id, searched_at, source, caller_kind, caller_id, client, words, words_cut, filters, keywords_only, page_limit, page_offset, broadened, shape, result_kinds, result_ids, steps, total_us, status, pipeline_version)
				values (gen_random_uuid(), now(), '/api/v1/search', 'user', 'alice', 'web', 'the lane', false, '{"projects":["PRV"],"project_count":1}', true, 1, 0, false, 'plain', '{issue}', '{PRV-1}', '[]', 1, 'ok', '1')`,
			`insert into search_opened_hits (search_id, rank, kind, item_id) select id, 1, 'issue', 'PRV-1' from search_records`,
		} {
			if _, err := database.Pool.Exec(ctx, statement); err != nil {
				return fmt.Errorf("%s: %w", statement, err)
			}
		}
		return nil
	}})
}

// storedKeys names each column of copyEmptyColumns that holds a value in a row.
func storedKeys(t *testing.T, database *store.Store) []string {
	t.Helper()
	filled, err := copyFilledColumns(t.Context(), database.Pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	return filled
}

func storedKeysText(t *testing.T, database *store.Store, query string) string {
	t.Helper()
	var text string
	if err := database.Pool.QueryRow(t.Context(), query).Scan(&text); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return text
}

// storedKeysModes leaves out the triggers of partitions, since the scrub drops a private project's
// partition of meaning_vectors.
const storedKeysModes = `select string_agg(concat_ws(' ', tgrelid::regclass, tgname, tgenabled), e'\n' order by tgrelid::regclass::text, tgname) from pg_trigger where not tgisinternal and tgparentid = 0`

// TestTheCopyEmptiesTheStoredKeys copies a source with stored keys twice over: without a stop, stopped
// when the keys are empty and the scrub has read nothing, stopped later in the scrub, and stopped in the
// multiply. At each stop no table that the copy keeps holds a stored key, and each trigger that fills
// one is off. Before a stopped copy goes on, it gets one more such trigger, as from a migration of a
// newer server. The one stopped later in the scrub first gets the comments' own trigger replaced, which
// turns it on, and their keys stored again. Each copy ends with the same number of rows in each table, no stored key in a row of the
// source or a replica, that trigger on and every other in the source's mode, and then stores the key of
// a comment that a server writes to a replica. Each ends with the server's own fill paused, and with
// nothing left of the source's.
func TestTheCopyEmptiesTheStoredKeys(t *testing.T) {
	t.Parallel()
	const whole = "without a stop"
	var mu sync.Mutex
	copies := map[string]map[string]int64{}
	t.Run("copy", func(t *testing.T) {
		for _, stop := range []string{whole, "stopped before the scrub reads", "stopped in the scrub", "stopped in the multiply"} {
			t.Run(stop, func(t *testing.T) {
				t.Parallel()
				database, ctx := openStoredKeysSource(t), t.Context()
				filled := storedKeys(t, database)
				for _, column := range []string{"comments.project_key", "artifacts.subject_project", "search_records.filter_project_keys", "search_opened_hits.maker_key"} {
					if !slices.Contains(filled, column) {
						t.Fatalf("the source holds stored keys in %v, want some in %s", filled, column)
					}
				}
				modes := storedKeysText(t, database, storedKeysModes)
				opts := copyOptions{CopyID: "stored-keys", Multiple: 2, PrivateProjects: []string{"PRV"}, SkipMigrate: true, RecoveryPoint: time.Now().Add(-72 * time.Hour).UTC()}
				run := func() error {
					_, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts)
					return err
				}
				exec := func(sql string) {
					t.Helper()
					if _, err := database.Pool.Exec(ctx, sql); err != nil {
						t.Fatalf("%s: %v", sql, err)
					}
				}
				switch stop {
				case "stopped before the scrub reads", "stopped in the scrub":
					if err := (copyProgress{pool: database.Pool, copyID: opts.CopyID}).ensure(ctx); err != nil {
						t.Fatal(err)
					}
					passes := `step <> '` + copyStepScrubStage + `'`
					if stop == "stopped in the scrub" {
						passes += ` or table_name = 'stored keys'`
					}
					exec(`alter table public.loadtest_copy_progress add constraint loadtest_stop check (` + passes + `)`)
					if err := run(); err == nil || !strings.Contains(err.Error(), "loadtest_stop") {
						t.Fatalf("the copy to be %s ended with %v", stop, err)
					}
					exec(`alter table public.loadtest_copy_progress drop constraint loadtest_stop`)
				case "stopped in the multiply":
					exec(`update key_fill_control set paused = true, stopped_because = 'comments: 23514'`)
					opts.StopAfterSteps = 1
					if err := run(); !errors.Is(err, errCopyStopped) {
						t.Fatalf("the copy to stop in its multiply ended with %v", err)
					}
					opts.StopAfterSteps = 0
				}
				if stop != whole {
					filled := slices.DeleteFunc(storedKeys(t, database), func(column string) bool {
						table, _, _ := strings.Cut(column, ".")
						return copyRules[table].Table == copyRuleOmit
					})
					if len(filled) > 0 {
						t.Errorf("the stopped copy holds stored keys in %v, want none in a table that it keeps", filled)
					}
					if on := storedKeysText(t, database, `select count(*)::text from pg_trigger t where t.tgenabled <> 'D' and `+copyKeyTriggers); on != "0" {
						t.Errorf("the stopped copy has %s triggers on that fill stored keys, want none", on)
					}
					if stop == "stopped in the scrub" {
						exec(storedKeysText(t, database, `select replace(pg_get_triggerdef(oid), 'CREATE TRIGGER', 'CREATE OR REPLACE TRIGGER') from pg_trigger where tgrelid = 'comments'::regclass and tgname = 'zz_row_security_stamp'`))
						exec(`update comments set project_key = project_key`)
						if keys := storedKeysText(t, database, `select string_agg(coalesce(project_key, 'none'), ',' order by project_key) from comments`); keys != "EMP,PRV" {
							t.Fatalf("the replaced trigger stored the keys %s, want EMP,PRV", keys)
						}
					}
					exec(`create trigger zz_row_security_stamp_added before insert or update on comments for each row execute function comments_row_security_stamp()`)
				}
				if err := run(); err != nil {
					t.Fatalf("the copy: %v", err)
				}
				if filled := storedKeys(t, database); len(filled) > 0 {
					t.Errorf("the copy holds stored keys in %v, want none", filled)
				}
				if fill := storedKeysText(t, database, `select concat_ws(' ', paused, go_on, num_nonnulls(stopped_because, last_repair, watched_until, first_started_at,
					size_at_first_start, graph_tuples_paused_at, waits_for, rest_until, rest_by)) from key_fill_control`); fill != "t 0 0" {
					t.Errorf("the copy's row of the server's fill reads %q, want it paused with nothing of the source's run", fill)
				}
				if stop != whole {
					if mode := storedKeysText(t, database, `select tgenabled::text from pg_trigger where tgname = 'zz_row_security_stamp_added'`); mode != "O" {
						t.Errorf("the copy left the trigger that it got while it was stopped in the mode %s, want O", mode)
					}
					exec(`drop trigger zz_row_security_stamp_added on comments`)
				}
				if after := storedKeysText(t, database, storedKeysModes); after != modes {
					t.Errorf("the copy left the triggers as\n%s\nwant\n%s", after, modes)
				}
				rows := map[string]int64{}
				meta, err := loadCopyTableMeta(ctx, database.Pool)
				if err != nil {
					t.Fatal(err)
				}
				for table := range meta {
					if !slices.Contains(copyOwnTables, table) {
						rows[table] = countTable(t, ctx, database.Pool, table)
					}
				}
				for table, want := range map[string]int64{"comments": 4, "question_document_removals": 2, "agent_sessions": 0, "session_history_complete": 0, "session_tuple_marks": 0, "key_fills": 0} {
					if rows[table] != want {
						t.Errorf("the copy holds %d rows of %s, want %d", rows[table], table, want)
					}
				}
				copyTestPost(t, newCopyTestServer(t, database), "/api/v1/issues/EMP-2/comments", `{"body":"A comment on the replica."}`)
				if key := storedKeysText(t, database, `select coalesce(string_agg(coalesce(project_key, 'none'), ','), 'no comment') from comments where body = 'A comment on the replica.'`); key != "EMP" {
					t.Errorf("the comment that a server wrote to the copy stores the key %s, want EMP", key)
				}
				mu.Lock()
				defer mu.Unlock()
				copies[stop] = rows
			})
		}
	})
	if t.Failed() {
		return
	}
	for stop, rows := range copies {
		for _, table := range slices.Sorted(maps.Keys(rows)) {
			if want := copies[whole][table]; rows[table] != want {
				t.Errorf("the copy %s holds %d rows of %s, want %d", stop, rows[table], table, want)
			}
		}
	}
}

// requireRefusedBeforeItWrites starts a copy of a source that it has to refuse with an error that says
// so, and finds no step recorded, each trigger in its mode and each stored key in its row.
func requireRefusedBeforeItWrites(t *testing.T, database *store.Store, says string) {
	t.Helper()
	const state = `select concat_ws(' ', (select string_agg(id || coalesce(project_key, ''), ',' order by id) from comments), (` + storedKeysModes + `))`
	before := storedKeysText(t, database, state)
	_, err := copyDatabase(t.Context(), newStoreTestCopyTarget(t, database), copyOptions{
		CopyID: "refused", Multiple: 2, PrivateProjects: []string{"PRV"}, SkipMigrate: true, RecoveryPoint: time.Now().Add(-72 * time.Hour).UTC()})
	if err == nil || !strings.Contains(err.Error(), says) {
		t.Errorf("the copy ended with %v, want a refusal that says %q", err, says)
	}
	if steps := storedKeysText(t, database, `select count(*)::text from public.loadtest_copy_progress`); steps != "0" {
		t.Errorf("the refused copy recorded %s steps, want none", steps)
	}
	if after := storedKeysText(t, database, state); after != before {
		t.Errorf("the refused copy left the comments' keys and the triggers as\n%s\nwant\n%s", after, before)
	}
}

// TestTheCopyStopsAtAValueThatNoServerWrites gives a value to one of the columns that the copy expects
// to be empty (copyEmptyColumns) in a table that no trigger fills. The copy names that column alone,
// although triggers have filled other tables of the source.
func TestTheCopyStopsAtAValueThatNoServerWrites(t *testing.T) {
	t.Parallel()
	database := openStoredKeysSource(t)
	if _, err := database.Pool.Exec(t.Context(), `insert into merge_bot_staging_left (repo, staging, number, head, issue_key, reason, run, test, target_project_keys)
		values ('acme/app', '60000000-0000-4000-8000-000000000002', 7, 'abc', 'EMP-1', 'failed', 1, 'unit', '{EMP}')`); err != nil {
		t.Fatal(err)
	}
	requireRefusedBeforeItWrites(t, database, "the source holds values in merge_bot_staging_left.target_project_keys, columns that")
}

// TestTheCopyKeepsThePullRequestsThatADepartureNames copies three departures from a staging: one whose
// other pull requests are not known, one that names none, and one of the private project that names two.
// Each keeps what it holds through the scrub and the multiply, and no replica gets a departure.
func TestTheCopyKeepsThePullRequestsThatADepartureNames(t *testing.T) {
	t.Parallel()
	database := openStoredKeysSource(t)
	if _, err := database.Pool.Exec(t.Context(), `insert into merge_bot_staging_left (repo, staging, number, head, issue_key, reason, run, test, named_pull_requests)
		select 'acme/app', '60000000-0000-4000-8000-000000000002', number, 'abc', issue, 'failed', 1, 'unit', named
		from (values (7, 'EMP-1', null), (8, 'EMP-1', '{}'), (9, 'PRV-1', '{7,8}'::integer[])) departure (number, issue, named)`); err != nil {
		t.Fatal(err)
	}
	if _, err := copyDatabase(t.Context(), newStoreTestCopyTarget(t, database), copyOptions{
		CopyID: "departures", Multiple: 2, PrivateProjects: []string{"PRV"}, SkipMigrate: true, RecoveryPoint: time.Now().Add(-72 * time.Hour).UTC()}); err != nil {
		t.Fatalf("copy departures that name pull requests: %v", err)
	}
	const want = `7 unknown, 8 {}, 9 {7,8}`
	if named := storedKeysText(t, database, `select string_agg(number || ' ' || coalesce(named_pull_requests::text, 'unknown'), ', ' order by number)
		from merge_bot_staging_left`); named != want {
		t.Errorf("the departures of the copy name %s, want %s", named, want)
	}
}

// TestTheCopyStopsAtACommentOfADirectConversation gives the source a comment of the kinds that the schema
// admits and no server writes yet, and the copy starts with none of them.
func TestTheCopyStopsAtACommentOfADirectConversation(t *testing.T) {
	t.Parallel()
	for name, owner := range map[string]string{
		"a session's":         `(direct_session_id, author, body) values ('ses-emp', `,
		"a broadcast's copy":  `(direct_session_id, broadcast_id, broadcast_position, author, body) values ('ses-emp', '60000000-0000-4000-8000-000000000003', 1, `,
		"an issue's, in part": `(issue_key, broadcast_id, broadcast_position, author, body) values ('EMP-1', '60000000-0000-4000-8000-000000000003', 1, `,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := openStoredKeysSource(t)
			if _, err := database.Pool.Exec(t.Context(), `insert into comments `+owner+`'{"kind":"user","id":"alice"}', 'The weir leaks at noon.')`); err != nil {
				t.Fatal(err)
			}
			requireRefusedBeforeItWrites(t, database, "the source holds 1 comments with a direct_session_id or a broadcast_id")
		})
	}
}

// TestTheCopyRefusesAKeyTriggerInAnotherMode copies a source with one trigger that fills stored keys
// always on and one off, a mode that the end of the copy would not give back.
func TestTheCopyRefusesAKeyTriggerInAnotherMode(t *testing.T) {
	t.Parallel()
	database := openStoredKeysSource(t)
	if _, err := database.Pool.Exec(t.Context(), `alter table comments enable always trigger zz_row_security_stamp;
		alter table session_titles disable trigger session_titles_writer_source`); err != nil {
		t.Fatal(err)
	}
	requireRefusedBeforeItWrites(t, database, "the source has the key triggers comments.zz_row_security_stamp, session_titles.session_titles_writer_source off or in another mode")
}

// TestTheEmptyingKeepsACheckThatARowBreaks empties the stored key of a comment that breaks a check added
// NOT VALID, as production adds some over older rows. A first try fails at a check of the emptied key,
// once the other is off. After each try the table holds the older check as it was.
func TestTheEmptyingKeepsACheckThatARowBreaks(t *testing.T) {
	t.Parallel()
	database, ctx := openStoredKeysSource(t), t.Context()
	colTypes, err := loadColumnTypes(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	exec := func(sql string) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	const checks = `select string_agg(concat_ws(' ', conname, pg_get_constraintdef(oid), convalidated), e'\n' order by conname) from pg_constraint where conrelid = 'comments'::regclass`
	exec(`alter table comments add constraint loadtest_older check (issue_key <> 'EMP-1') not valid`)
	source := storedKeysText(t, database, checks)
	exec(`alter table comments add constraint loadtest_stop check (issue_key <> 'EMP-1' or project_key is not null)`)
	if err := emptyStoredKeys(ctx, database.Pool, colTypes, nil); err == nil || !strings.Contains(err.Error(), "loadtest_stop") {
		t.Fatalf("the emptying to stop at a check ended with %v", err)
	}
	exec(`alter table comments drop constraint loadtest_stop`)
	if after := storedKeysText(t, database, checks); after != source {
		t.Errorf("the stopped emptying left the constraints\n%s\nwant\n%s", after, source)
	}
	if err := emptyStoredKeys(ctx, database.Pool, colTypes, nil); err != nil {
		t.Fatalf("empty the key of a comment that breaks a check: %v", err)
	}
	if after := storedKeysText(t, database, checks); after != source {
		t.Errorf("the emptying left the constraints\n%s\nwant\n%s", after, source)
	}
	if filled := storedKeys(t, database); slices.Contains(filled, "comments.project_key") {
		t.Errorf("the emptying left stored keys in %v, want none in comments", filled)
	}
}

// TestATableWithoutStoredKeysIsNotWritten empties the stored keys of a source two times. The first
// writes the rows that hold one, and the second writes no row and turns no trigger off or on.
func TestATableWithoutStoredKeysIsNotWritten(t *testing.T) {
	t.Parallel()
	database := openStoredKeysSource(t)
	colTypes, err := loadColumnTypes(t.Context(), database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	written := func() string {
		t.Helper()
		if err := emptyStoredKeys(t.Context(), database.Pool, colTypes, nil); err != nil {
			t.Fatal(err)
		}
		return storedKeysText(t, database, `select concat_ws(' ', (select string_agg(ctid::text || xmin, ',' order by id) from comments),
			(select string_agg(ctid::text || xmin, ',' order by id) from artifacts), (select string_agg(oid::text || xmin, ',' order by oid) from pg_trigger))`)
	}
	source := storedKeysText(t, database, `select string_agg(ctid::text || xmin, ',' order by id) from comments`)
	first := written()
	if strings.HasPrefix(first, source) {
		t.Fatal("the first call wrote no comment")
	}
	if again := written(); again != first {
		t.Errorf("the second call wrote a row or a trigger's mode: it left\n%s\nwant\n%s", again, first)
	}
}

// TestTheCopyNamesEachStoredKeyOfTheServer reads the columns that the server's row security keeps in
// each table from the server's own classes, and looks for each that the schema holds. In a table whose
// rows the copy keeps, it is a column of copyEmptyColumns or one that the table's rule maps. In a table
// whose rows the copy drops, it is a column of copyEmptyColumns, but for the project of a row that is
// the project's own (Placed), which no trigger fills.
func TestTheCopyNamesEachStoredKeyOfTheServer(t *testing.T) {
	t.Parallel()
	meta, err := loadCopyTableMeta(t.Context(), storetest.Open(t).Pool)
	if err != nil {
		t.Fatal(err)
	}
	stored := 0
	for _, table := range slices.Sorted(maps.Keys(store.RowSecurityClasses)) {
		class, rule := store.RowSecurityClasses[table], copyRules[table]
		if meta[table] == nil || class.PartitionOf != "" {
			continue
		}
		columns := store.RowSecurityClasses.KeyColumns(table)
		if class.HasTargets() {
			columns = append(columns, "copied_project_keys", "copied_owner_required", "copied_parties")
		}
		if class.Writer && !class.TargetOnly {
			columns = append(columns, "writer_project", "writer_person", "writer_recorded", "writer_decides", "writer_project_known", "writer_origin", "recipient_project")
		}
		if class.Recipient != "" {
			columns = append(columns, "recipient_person", "recipient_decided")
		}
		for _, column := range columns {
			if meta[table].column(column).Name == "" {
				continue
			}
			stored++
			named := slices.Contains(copyEmptyOf(table), column)
			switch rule.Table {
			case copyRuleReplicate, copyRuleGlobal:
				// The inventory asks for no class of a boolean, so each column stands here as a text.
				named = named || len(copyRuleInventoryFailures([]string{table}, map[string][]schemaColumn{table: {{Table: table, Name: column, DataType: "text", UDTName: "text"}}}, nil, false)) == 0
			default:
				named = named || class.Placed != ""
			}
			if !named {
				t.Errorf("the server stores a row's key in %s.%s, which neither copyEmptyColumns nor the table's rule names", table, column)
			}
		}
	}
	if stored == 0 {
		t.Fatal("the schema holds no column of the server's classes, so the test reads nothing")
	}
}
