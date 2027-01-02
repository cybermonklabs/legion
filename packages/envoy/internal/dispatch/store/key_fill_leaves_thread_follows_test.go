//go:build testhooks

package store

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	threadFollows              = "comment_thread_follows"
	threadFollowsLeavesVersion = 20270102034217
)

func TestTheKeyFillAndAChangeOfACommentPassThreadFollowsBy(t *testing.T) {
	t.Parallel()
	var filled, written []string
	for _, fill := range rowSecurityKeyFills() {
		filled = append(filled, fill.table)
	}
	for _, step := range RowSecurityClasses.propagationSteps("comments", activePropagationTables(RowSecurityClasses)) {
		written = append(written, step.table)
	}
	for by, tables := range map[string][]string{"the key fill": filled, "a change of a comment": written} {
		if slices.Contains(tables, threadFollows) {
			t.Errorf("%s still walks %s", by, threadFollows)
		}
		if !slices.Contains(tables, "comment_mentions") {
			t.Errorf("control: %s does not walk comment_mentions, which stays", by)
		}
	}
}

func seedFollowedThreadToMove(t *testing.T, db *Store) {
	t.Helper()
	facts.LoadHandWrittenRows(t, db.Pool)
	seedFollowedComments(t, db)
	changeRow(t, db, `insert into projects (key, name, default_assignee) values ('FLX', 'Elsewhere', 'alice@example.com')`)
	changeRow(t, db, `insert into comment_mentions (comment_id, target, delivery) values ($1, 'alice', 'btw')`, followedDocumentComment)
	followedBefore(t, db, followedDocumentComment, "follower", true, "alice")
}

func requireProjectsOfFollowedThread(t *testing.T, db *Store, when string, want map[string]string) {
	t.Helper()
	held := map[string]string{}
	for table := range want {
		held[table] = readText(t, db, `select coalesce(string_agg(distinct coalesce(project_key, 'none'), ' '), 'no row') from `+table)
	}
	if !maps.Equal(held, want) {
		t.Errorf("%s the rows hold the projects %v, want %v", when, held, want)
	}
}

// TestAThreadMovesAndTheKeyFillEndsWithNoTableOfFollows gives the table another name, so whatever still walks it fails.
func TestAThreadMovesAndTheKeyFillEndsWithNoTableOfFollows(t *testing.T) {
	t.Parallel()
	db := openTestStore(t)
	seedFollowedThreadToMove(t, db)
	requireProjectsOfFollowedThread(t, db, "at first", map[string]string{threadFollows: "FLW", "comment_mentions": "FLW"})
	changeRow(t, db, `alter table comment_thread_follows rename to comment_thread_follows_gone`)
	for what, statement := range map[string]string{
		"moves":    `update artifacts set project_key = 'FLX' where id = $1`,
		"is saved": `update comments set body = 'Said anew.' where artifact_id = $1`,
	} {
		if _, err := db.Pool.Exec(t.Context(), statement, followedDocument); err != nil {
			t.Errorf("the thread %s: %v", what, err)
		}
	}
	if err := pgx.BeginFunc(t.Context(), db.Pool, func(tx pgx.Tx) error {
		return inReplicaRole(t.Context(), tx, `update comments set project_key = null, target_project_keys = null`, `update comment_mentions set project_key = null`)
	}); err != nil {
		t.Fatal(err)
	}
	fillRowSecurityKeys(t, db)
	changeRow(t, db, `alter table comment_thread_follows_gone rename to comment_thread_follows`)
	requireProjectsOfFollowedThread(t, db, "after the move and the key fill", map[string]string{threadFollows: "FLW", "comment_mentions": "FLX"})
}

func TestTheKeyFillEndsWhereverTheStepsOfItStand(t *testing.T) {
	t.Parallel()
	for name, statement := range map[string]string{
		"every row is gone":                  `delete from key_fills`,
		"a restore opened every row again":   `update key_fills set next_block = 0, stale = 0, done_at = null`,
		"an older server began a gone table": `insert into key_fills (table_name, started_at) values ('decision_keeps', now())`,
		"only thread follows were begun":     `update key_fills set started_at = now(), done_at = null where table_name = 'comment_thread_follows'`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := openTestStore(t)
			seedFollowedThreadToMove(t, db)
			fillRowSecurityKeys(t, db)
			changeRow(t, db, statement)
			fillRowSecurityKeys(t, db)
			if left, err := keyFillsLeft(t.Context(), db.Pool); err != nil || len(left) != 0 {
				t.Errorf("the key fill lacks %q (%v), want nothing", left, err)
			}
		})
	}
}

type stepOfFill struct {
	Next, Stale, Filled int64
	Started, Done       string
}

func readStepOfThreadFollows(t *testing.T, db *Store) stepOfFill {
	t.Helper()
	rows, err := db.Pool.Query(t.Context(), `
		select next_block, stale, filled,
		       case when started_at is null then 'never' when started_at < '2026-12-31' then 'earlier' when started_at = done_at then 'with its end' else 'apart' end,
		       case when done_at is null then 'open' when done_at < '2026-12-31' then 'earlier' else 'done' end
		from key_fills where table_name = $1`, threadFollows)
	if err != nil {
		t.Fatal(err)
	}
	step, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[stepOfFill])
	if err != nil {
		t.Fatalf("read the step of %s: %v", threadFollows, err)
	}
	return step
}

func TestTheStepOfThreadFollowsIsDoneWhereverTheFillStood(t *testing.T) {
	t.Parallel()
	for _, stand := range []struct {
		name, before string
		want         stepOfFill
	}{
		{"no server named it", ``, stepOfFill{Started: "with its end", Done: "done"}},
		{"it is named", `insert into key_fills (table_name) values ('comment_thread_follows')`, stepOfFill{Started: "with its end", Done: "done"}},
		{"it has begun", `insert into key_fills (table_name, next_block, stale, filled, started_at) values ('comment_thread_follows', 7, 2, 5, '2026-12-20Z')`,
			stepOfFill{Filled: 5, Started: "earlier", Done: "done"}},
		{"it has ended", `insert into key_fills (table_name, filled, started_at, done_at) values ('comment_thread_follows', 4, '2026-12-20Z', '2026-12-21Z')`,
			stepOfFill{Filled: 4, Started: "earlier", Done: "earlier"}},
	} {
		t.Run(stand.name, func(t *testing.T) {
			t.Parallel()
			before := migrationBefore(t, threadFollowsLeavesVersion)
			db := openMigratedTestStore(t, before)
			if stand.before != "" {
				changeRow(t, db, stand.before)
			}
			holder, _ := beginRowSecurityTransaction(t, testwait.Context(t), db, pgx.TxOptions{})
			if _, err := holder.Exec(t.Context(), `lock table comments, comment_thread_follows in access exclusive mode`); err != nil {
				t.Fatal(err)
			}
			migrateAbove(t, db, before, threadFollowsLeavesVersion)
			if step := readStepOfThreadFollows(t, db); step != stand.want {
				t.Errorf("after the migration beside a transaction that holds the table, the step reads %+v, want %+v", step, stand.want)
			}
			changeRow(t, db, `insert into key_fills (table_name) select unnest($1::text[]) on conflict (table_name) do nothing`, []string{threadFollows})
			if step := readStepOfThreadFollows(t, db); step != stand.want {
				t.Errorf("after an earlier server named its steps, the step reads %+v, want %+v", step, stand.want)
			}
		})
	}
}

// TestAnEarlierKeyFillAtThreadFollowsEndsWithItsStepDone runs the migration while a batch of the release before holds the
// step, and while that fill is about to begin its next batch.
func TestAnEarlierKeyFillAtThreadFollowsEndsWithItsStepDone(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	before := migrationBefore(t, threadFollowsLeavesVersion)
	db := openMigratedTestStore(t, before)
	seedFollowedThreadToMove(t, db)
	if err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		return inReplicaRole(ctx, tx, `update comment_thread_follows set project_key = null, target_project_keys = null`)
	}); err != nil {
		t.Fatal(err)
	}
	earlier := cloneRowSecurityClasses(RowSecurityClasses)
	table := earlier[threadFollows]
	table.Leaving = ""
	earlier[threadFollows] = table
	fills := slices.DeleteFunc(earlier.keyFills(), func(fill keyFill) bool { return fill.table != threadFollows })
	if len(fills) != 1 {
		t.Fatalf("the key fill of the release before has %d steps for %s, want one", len(fills), threadFollows)
	}
	fill := holdKeyFillOf(t, db, earlier, fills)

	batch, _ := beginRowSecurityTransaction(t, ctx, db, pgx.TxOptions{})
	if _, err := batch.Exec(ctx, `update key_fills set next_block = 3, stale = 1, filled = 64, done_at = null where table_name = $1`, threadFollows); err != nil {
		t.Fatal(err)
	}
	migration := make(chan error, 1)
	go func() { migration <- db.MigrateThrough(context.WithoutCancel(ctx), threadFollowsLeavesVersion) }()
	testwait.Eventually(t, "the migration to wait for the batch", func() bool {
		return readText(t, db, `select exists (select from pg_stat_activity where datname = current_database() and wait_event_type = 'Lock'
			and query like '%insert into public.key_fills as fill%' and pid <> pg_backend_pid())::text`) == "true"
	})
	if err := batch.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the migration", migration); err != nil {
		t.Fatal(err)
	}
	want := stepOfFill{Filled: 64, Started: "apart", Done: "done"}
	if step := readStepOfThreadFollows(t, db); step != want {
		t.Errorf("after the migration behind a batch, the step reads %+v, want %+v", step, want)
	}
	fill.release()
	if err := testwait.Receive(t, "the key fill of the release before", fill.ended); err != nil {
		t.Errorf("the key fill of the release before ends with %v", err)
	}
	if step := readStepOfThreadFollows(t, db); step != want {
		t.Errorf("after the next batch of the release before, the step reads %+v, want %+v", step, want)
	}
}

func TestTheKeyFillWaitsForNoRowOfATableThatLeftIt(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	waiting := func() string {
		t.Helper()
		return readText(t, database, `select coalesce(waits_for, 'nothing') from key_fill_control`)
	}
	note := func(migration bool, tables ...string) string {
		t.Helper()
		changeRow(t, database, `update key_fill_control set waits_for = null`)
		for _, table := range tables {
			if err := database.waitForRow(t.Context(), &unfinishedRowError{table: table, row: "(4,5) of " + table, reason: "a reason"}, table); err != nil {
				t.Fatal(err)
			}
			if noted := waiting(); !strings.Contains(noted, waitsForRowOf+table+", (4,5)") {
				t.Fatalf("the key fill waits for %q, want a row of %s in it", noted, table)
			}
		}
		if migration {
			changeRow(t, database, `update key_fill_control set waits_for = concat_ws(E'\n', $1::text, waits_for)`, waitsForMigration)
		}
		return waiting()
	}
	for _, test := range []struct {
		name          string
		tables, stays []string
	}{
		{"beside a row of another table", []string{threadFollows, "comments"}, []string{"comments"}},
		{"alone", []string{threadFollows}, nil},
		{"not at all", []string{"comments"}, []string{"comments"}},
	} {
		for _, migration := range []bool{false, true} {
			want := note(migration, test.stays...)
			note(migration, test.tables...)
			if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, nil); err != nil {
				t.Fatal(err)
			}
			if waits := waiting(); waits != want {
				t.Errorf("with a row of a table that left %s, and a migration %t, the key fill waits for %q, want %q", test.name, migration, waits, want)
			}
		}
	}
}

func TestOnlyItsOwnTriggersNameThreadFollows(t *testing.T) {
	t.Parallel()
	db := openTestStore(t)
	rows, err := db.Pool.Query(t.Context(), `select p.proname, true from pg_proc p join pg_namespace n on n.oid = p.pronamespace
		where n.nspname = 'public' and position('comment_thread_follow' in p.proname || p.prosrc || pg_get_function_arguments(p.oid)) <> 0`)
	if err != nil {
		t.Fatal(err)
	}
	named := map[string]bool{}
	var name string
	var found bool
	if _, err := pgx.ForEachRow(rows, []any{&name, &found}, func() error { named[name] = found; return nil }); err != nil {
		t.Fatal(err)
	}
	if want := map[string]bool{"comment_thread_follow_linked": true, "comment_thread_follows_link": true,
		"comment_thread_follows_row_security_stamp": true, "link_comment_thread_follow": true}; !maps.Equal(named, want) {
		t.Errorf("the functions that name %s are %v, want %v", threadFollows, slices.Sorted(maps.Keys(named)), slices.Sorted(maps.Keys(want)))
	}
}
