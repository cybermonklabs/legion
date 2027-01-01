//go:build testhooks

package store

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	comparesItsColumns = "compares the columns that it works from before and after, finds them equal, and writes nothing"
	getsNoRow          = "is called with no row, and writes nothing"
	keepsTheMark       = "lets the row through as it is, since its mark did not move"
)

var propagatedKeyRuns = map[string]string{
	"artifacts_scope_marks":                 comparesItsColumns,
	"asks_scope_marks":                      comparesItsColumns,
	"backlink_mark_artifacts":               comparesItsColumns,
	"backlink_mark_ask_block_refs":          comparesItsColumns,
	"backlink_mark_ask_blocks":              comparesItsColumns,
	"backlink_mark_block_refs":              comparesItsColumns,
	"backlink_mark_comment_block_refs":      comparesItsColumns,
	"backlink_mark_comment_blocks":          comparesItsColumns,
	"backlink_mark_document_blocks":         comparesItsColumns,
	"backlink_mark_links":                   getsNoRow,
	"backlink_mark_message_block_refs":      comparesItsColumns,
	"backlink_mark_message_blocks":          comparesItsColumns,
	"backlink_mark_pending":                 getsNoRow,
	"backlink_mark_refs":                    comparesItsColumns,
	"comment_list_marks_guard":              keepsTheMark,
	"comment_side_table_watermark":          comparesItsColumns,
	"comment_watermarks_guard":              keepsTheMark,
	"comments_scope_marks":                  comparesItsColumns,
	"comments_watermark":                    comparesItsColumns,
	"delivery_run_jobs_changed":             comparesItsColumns,
	"delivery_runs_changed":                 comparesItsColumns,
	"issue_facts_changed":                   comparesItsColumns,
	"issue_filings_changed":                 comparesItsColumns,
	"maintain_pull_request_item_claims":     getsNoRow,
	"meaning_vectors_embedding_clear_stmt":  comparesItsColumns,
	"merge_window_notify":                   comparesItsColumns,
	"messages_scope_marks":                  comparesItsColumns,
	"note_search_items_unwritten":           "asks PostgreSQL whether the change gave an index an entry, finds that it gave none, and writes nothing",
	"pull_request_former_heads_item_heads":  comparesItsColumns,
	"pull_request_item_claim_marks_notify":  getsNoRow,
	"search_coverage_count_embeddings":      comparesItsColumns,
	"search_items_word_counts_after_update": comparesItsColumns,
	"search_upkeep_embedding_rows":          comparesItsColumns,
	"search_upkeep_has_switched":            "reads for search_coverage_count_embeddings whether search upkeep has switched, and writes nothing",
	"search_word_counts_add":                getsNoRow,
}

type keyWork struct{ ran, written, notified []string }

// TestAPropagatedKeyDoesNoOtherWork gives a stored row of every table that a propagation updates its first keys, with the
// assignment that the propagation sends, and directly, as the fill of the table does. PostgreSQL counts the functions that run, the rows that change in any other table,
// and what is sent. The control plants a trigger that writes and sends.
func TestAPropagatedKeyDoesNoOtherWork(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	facts.LoadHandWrittenRows(t, database.Pool)
	columns := propagatedColumns(t, database)
	beginKeyFills(t, database)
	seedContentProjects(t, database)
	seedContentCatalog(t, database, slices.Sorted(maps.Keys(columns)))
	contentExec(t, database, `update document_edit_notices set due_at = now()`)
	changeRow(t, database, `do $$
declare passes record;
begin
  for passes in select tgrelid::regclass parent, tgname from pg_trigger where tgname like 'zz\_row\_security\_propagate%' loop
    execute format('alter table %s disable trigger %I', passes.parent, passes.tgname);
  end loop;
end $$`)

	work := workOfFirstKeys(t, database, columns)
	requireJudgedFunctions(t, work.ran, propagatedKeyRuns)
	if len(work.written) > 0 {
		t.Errorf("a change of keys alone changes other rows (inserted/updated/deleted): %s", strings.Join(work.written, "; "))
	}
	if len(work.notified) > 0 {
		t.Errorf("a change of keys alone notifies %v", work.notified)
	}

	changeRow(t, database, `create table planted_rows (id int);
create function planted_work() returns trigger language plpgsql as $$ begin insert into planted_rows values (1); perform pg_notify('planted_channel', ''); return null; end $$;
create trigger planted_work after update on comments for each row execute function planted_work()`)
	planted := workOfFirstKeys(t, database, map[string]string{"comments": columns["comments"]})
	if !slices.Contains(planted.ran, "planted_work") || !slices.Equal(planted.written, []string{"comments: planted_rows 1/0/0"}) || !slices.Equal(planted.notified, []string{"planted_channel"}) {
		t.Errorf("control: a trigger that writes a row and sends a notification is found as %+v", planted)
	}
}

// TestEveryTriggerThatSeesAKeyAloneIsJudged holds JudgedTriggers to the database: it names exactly the triggers of other
// work that run before an update of the keys alone, in the tables that a propagation updates.
func TestEveryTriggerThatSeesAKeyAloneIsJudged(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	var seen, judged []string
	for table, column := range propagatedColumns(t, database) {
		seen = append(seen, readNames(t, database.Pool, fmt.Sprintf(`select g.tgrelid::regclass || '.' || g.tgname from pg_trigger g
			where g.tgrelid = 'public.%s'::regclass and not g.tgisinternal and g.tgtype & 19 = 19 and g.tgname not like 'zz\_row\_security\_%%'
			and (cardinality(g.tgattr::int2[]) = 0 or (select attnum from pg_attribute where attrelid = g.tgrelid and attname = '%s') = any(g.tgattr::int2[]))`, table, column))...)
		for name, reason := range RowSecurityClasses[table].JudgedTriggers {
			if reason == "" {
				t.Errorf("JudgedTriggers names %s of %s without a reason", name, table)
			}
			judged = append(judged, table+"."+name)
		}
	}
	slices.Sort(seen)
	slices.Sort(judged)
	if !slices.Equal(seen, judged) || len(seen) == 0 {
		t.Errorf("the triggers that run before an update of the keys alone are %v, and JudgedTriggers names %v", seen, judged)
	}
}

func propagatedColumns(t *testing.T, database *Store) map[string]string {
	t.Helper()
	columns := map[string]string{}
	for _, update := range readNames(t, database.Pool, `select distinct assigned[1] || ' ' || assigned[2]
		from pg_proc p, regexp_matches(p.prosrc, 'update public\.(\w+) \w\s+set "(\w+)" = ', 'g') assigned
		where p.pronamespace = 'public'::regnamespace and p.proname like '%\_row\_security\_propagate'`) {
		table, column, _ := strings.Cut(update, " ")
		if columns[table] != "" {
			t.Fatalf("propagations assign both %s and %s of %s", columns[table], column, table)
		}
		columns[table] = column
	}
	if columns["comments"] == "" || columns["document_edit_notices"] == "" {
		t.Fatalf("the installed propagations update %v, without comments or document_edit_notices", columns)
	}
	return columns
}

func workOfFirstKeys(t *testing.T, database *Store, columns map[string]string) keyWork {
	t.Helper()
	ctx := testwait.Context(t)
	const allSent = "all_sent"
	listener, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close(ctx) }()
	for _, channel := range append(readNames(t, database.Pool, `select distinct sent[1] from pg_proc p, regexp_matches(p.prosrc, 'pg_notify\(''(\w+)''', 'g') sent
		where p.pronamespace = 'public'::regnamespace`), allSent) {
		if _, err := listener.Exec(ctx, "listen "+pgx.Identifier{channel}.Sanitize()); err != nil {
			t.Fatal(err)
		}
	}

	var work keyWork
	work.ran = functionsRunBy(t, database, func(counted *Store) error {
		for _, table := range slices.Sorted(maps.Keys(columns)) {
			class := RowSecurityClasses[table]
			keys := []string{class.TargetColumn()}
			if !class.TargetOnly || class.sourceRuled() {
				_, keys = rowSecurityStoredProtection(t, database, table)
			}
			unkeyed := make([]string, len(keys))
			for i, key := range keys {
				unkeyed[i] = pgx.Identifier{key}.Sanitize() + " = null"
			}
			relation, column := pgx.Identifier{"public", table}.Sanitize(), pgx.Identifier{columns[table]}.Sanitize()
			if err := pgx.BeginFunc(ctx, counted.Pool, func(tx pgx.Tx) error {
				for _, statement := range []string{
					"set local session_replication_role = replica",
					"update " + relation + " set " + strings.Join(unkeyed, ", "),
					"set local session_replication_role = origin",
					"set local " + keyFillTable + " = '" + table + "'",
				} {
					if _, err := tx.Exec(ctx, statement); err != nil {
						return fmt.Errorf("%s: %w", statement, err)
					}
				}
				var before, after string
				rows := "select coalesce(string_agg(to_jsonb(r)::text, ',' order by to_jsonb(r)::text), '') from " + relation + " r"
				if err := tx.QueryRow(ctx, rows).Scan(&before); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, "update "+relation+" set "+column+" = "+column); err != nil {
					return fmt.Errorf("give %s its keys: %w", table, err)
				}
				if _, err := tx.Exec(ctx, "set constraints all immediate"); err != nil {
					return fmt.Errorf("run the deferred triggers of %s: %w", table, err)
				}
				if err := tx.QueryRow(ctx, rows).Scan(&after); err != nil {
					return err
				}
				if before == after {
					t.Errorf("the assignment of a propagation gives no row of %s a key: %s", table, after)
				}
				var others string
				if err := tx.QueryRow(ctx, `select coalesce(string_agg(format('%s %s/%s/%s', relname, n_tup_ins, n_tup_upd, n_tup_del), ', ' order by relname), '')
					from pg_stat_xact_user_tables where schemaname = 'public' and n_tup_ins + n_tup_upd + n_tup_del > 0
					and relname <> $1 and relid not in (select relid from pg_partition_tree(('public.' || $1)::regclass))`, table).Scan(&others); err != nil {
					return err
				}
				if others != "" {
					work.written = append(work.written, table+": "+others)
				}
				_, err := tx.Exec(ctx, "select pg_stat_force_next_flush()")
				return err
			}); err != nil {
				return err
			}
		}
		return nil
	})

	changeRow(t, database, `select pg_notify($1, '')`, allSent)
	for {
		notification, err := listener.WaitForNotification(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if notification.Channel == allSent {
			slices.Sort(work.notified)
			return work
		}
		if !slices.Contains(work.notified, notification.Channel) {
			work.notified = append(work.notified, notification.Channel)
		}
	}
}
