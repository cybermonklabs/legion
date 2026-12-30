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
// the public project EMP holds the key of PRV, which the copies call private, the server's fill of the
// comments' keys has begun, and one of the triggers that fill keys is always on. The tables that say how
// far such work has come, agent_sessions and the list of removed documents hold a row each.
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
			`alter table comments enable always trigger zz_row_security_stamp`,
			`insert into agent_sessions (id) values ('ses-emp')`,
			`insert into session_history_complete (complete_from) values (now())`,
			`insert into session_tuple_marks (session_id) values ('ses-emp')`,
			`insert into question_document_removals (artifact_id) values ('60000000-0000-4000-8000-000000000001')`,
			`insert into key_fills (table_name, started_at) values ('comments', now()) on conflict (table_name) do update set started_at = excluded.started_at`,
		} {
			if _, err := database.Pool.Exec(ctx, statement); err != nil {
				return fmt.Errorf("%s: %w", statement, err)
			}
		}
		return nil
	}})
}

// copyFilledColumns names each column of copyEmptyColumns that holds a value in a row.
func copyFilledColumns(t *testing.T, pool *store.Pool) []string {
	t.Helper()
	meta, err := loadCopyTableMeta(t.Context(), pool)
	if err != nil {
		t.Fatal(err)
	}
	var filled []string
	for _, table := range slices.Sorted(maps.Keys(meta)) {
		var held, values []string
		for _, column := range copyEmptyOf(table) {
			if meta[table].column(column).Name != "" {
				held = append(held, column)
				values = append(values, "count("+quoteIdent(column)+") > 0")
			}
		}
		if len(held) == 0 {
			continue
		}
		var has []bool
		if err := pool.QueryRow(t.Context(), fmt.Sprintf("select array[%s] from %s", strings.Join(values, ", "), quoteIdent(table))).Scan(&has); err != nil {
			t.Fatalf("read the stored keys of %s: %v", table, err)
		}
		for i, column := range held {
			if has[i] {
				filled = append(filled, table+"."+column)
			}
		}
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

const storedKeysModes = `select string_agg(concat_ws(' ', tgrelid::regclass, tgname, tgenabled), e'\n' order by tgrelid::regclass::text, tgname) from pg_trigger where not tgisinternal`

// TestTheCopyEmptiesTheStoredKeys copies a source with stored keys twice over: without a stop, stopped
// when the keys are empty and the scrub has read nothing, and stopped in the multiply. At each stop no
// table that the copy keeps holds a stored key, and each trigger that fills one is off. Each copy ends
// with the same number of rows in each table, no stored key in a row of the source or a replica, and
// every trigger in the source's mode, and then stores the key of a comment that a server writes to a
// replica.
func TestTheCopyEmptiesTheStoredKeys(t *testing.T) {
	t.Parallel()
	const whole = "without a stop"
	var mu sync.Mutex
	copies := map[string]map[string]int64{}
	t.Run("copy", func(t *testing.T) {
		for _, stop := range []string{whole, "stopped before the scrub reads", "stopped in the multiply"} {
			t.Run(stop, func(t *testing.T) {
				t.Parallel()
				database, ctx := openStoredKeysSource(t), t.Context()
				if filled := copyFilledColumns(t, database.Pool); !slices.Contains(filled, "comments.project_key") || !slices.Contains(filled, "artifacts.subject_project") {
					t.Fatalf("the source holds stored keys in %v, want some of its comments and its documents", filled)
				}
				modes := storedKeysText(t, database, storedKeysModes)
				if !strings.Contains(modes, "comments zz_row_security_stamp A") {
					t.Fatal("no trigger of the source that fills a key is always on")
				}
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
				case "stopped before the scrub reads":
					if err := (copyProgress{pool: database.Pool, copyID: opts.CopyID}).ensure(ctx); err != nil {
						t.Fatal(err)
					}
					exec(`alter table public.loadtest_copy_progress add constraint loadtest_stop check (step <> '` + copyStepScrubStage + `')`)
					if err := run(); err == nil || !strings.Contains(err.Error(), "loadtest_stop") {
						t.Fatalf("the copy to stop before the scrub reads ended with %v", err)
					}
					exec(`alter table public.loadtest_copy_progress drop constraint loadtest_stop`)
				case "stopped in the multiply":
					opts.StopAfterSteps = 1
					if err := run(); !errors.Is(err, errCopyStopped) {
						t.Fatalf("the copy to stop in its multiply ended with %v", err)
					}
					opts.StopAfterSteps = 0
				}
				if stop != whole {
					filled := slices.DeleteFunc(copyFilledColumns(t, database.Pool), func(column string) bool {
						table, _, _ := strings.Cut(column, ".")
						return copyRules[table].Table == copyRuleOmit
					})
					if len(filled) > 0 {
						t.Errorf("the stopped copy holds stored keys in %v, want none in a table that it keeps", filled)
					}
					if on := storedKeysText(t, database, `select count(*)::text from pg_trigger t where t.tgenabled <> 'D' and `+copyKeyTriggers); on != "0" {
						t.Errorf("the stopped copy has %s triggers on that fill stored keys, want none", on)
					}
				}
				if err := run(); err != nil {
					t.Fatalf("the copy: %v", err)
				}
				if filled := copyFilledColumns(t, database.Pool); len(filled) > 0 {
					t.Errorf("the copy holds stored keys in %v, want none", filled)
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
						rows[table] = countTable(t, ctx, database.Pool, quoteIdent(table))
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
