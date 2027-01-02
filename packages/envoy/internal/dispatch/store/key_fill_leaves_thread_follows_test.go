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
		"every row is gone":                `delete from key_fills`,
		"a restore opened every row again": `update key_fills set next_block = 0, stale = 0, done_at = null`,
		"only thread follows were begun":   `update key_fills set started_at = now(), done_at = null where table_name = 'comment_thread_follows'`,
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

func requireStepOfFill(t *testing.T, db *Store, when, table string, want stepOfFill) {
	t.Helper()
	rows, err := db.Pool.Query(t.Context(), `
		select next_block, stale, filled,
		       case when started_at is null then 'never' when started_at < '2026-12-31' then 'earlier' when started_at = done_at then 'with its end' else 'apart' end,
		       case when done_at is null then 'open' when done_at < '2026-12-31' then 'earlier' else 'done' end
		from key_fills where table_name = $1`, table)
	if err != nil {
		t.Fatal(err)
	}
	step, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[stepOfFill])
	if err != nil {
		t.Fatalf("%s, read the step of %s: %v", when, table, err)
	}
	if step != want {
		t.Errorf("%s the step of %s reads %+v, want %+v", when, table, step, want)
	}
}

// requireStepsDoneWhereverTheFillStood applies the migration of version beside a transaction that holds tables, and the
// tables that pass their keys on to them.
func requireStepsDoneWhereverTheFillStood(t *testing.T, version int, tables ...string) {
	t.Helper()
	for _, stand := range []struct {
		name, before string
		want         stepOfFill
	}{
		{"no server named it", `select unnest($1::text[])`, stepOfFill{Started: "with its end", Done: "done"}},
		{"it is named", `insert into key_fills (table_name) select unnest($1::text[])`, stepOfFill{Started: "with its end", Done: "done"}},
		{"it has begun", `insert into key_fills (table_name, next_block, stale, filled, started_at) select unnest($1::text[]), 7, 2, 5, '2026-12-20Z'`,
			stepOfFill{Filled: 5, Started: "earlier", Done: "done"}},
		{"it has ended", `insert into key_fills (table_name, filled, started_at, done_at) select unnest($1::text[]), 4, '2026-12-20Z', '2026-12-21Z'`,
			stepOfFill{Filled: 4, Started: "earlier", Done: "earlier"}},
	} {
		t.Run(stand.name, func(t *testing.T) {
			t.Parallel()
			before := migrationBefore(t, version)
			db := openMigratedTestStore(t, before)
			changeRow(t, db, stand.before, tables)
			holder, _ := beginRowSecurityTransaction(t, testwait.Context(t), db, pgx.TxOptions{})
			if _, err := holder.Exec(t.Context(), `lock table comments, messages, `+strings.Join(tables, ", ")+` in access exclusive mode`); err != nil {
				t.Fatal(err)
			}
			migrateAbove(t, db, before, version)
			for _, table := range tables {
				requireStepOfFill(t, db, "after the migration beside a transaction that holds the table,", table, stand.want)
			}
			changeRow(t, db, `insert into key_fills (table_name) select unnest($1::text[]) on conflict (table_name) do nothing`, tables)
			for _, table := range tables {
				requireStepOfFill(t, db, "after an earlier server named its steps,", table, stand.want)
			}
		})
	}
}

func TestTheStepOfThreadFollowsIsDoneWhereverTheFillStood(t *testing.T) {
	t.Parallel()
	requireStepsDoneWhereverTheFillStood(t, threadFollowsLeavesVersion, threadFollows)
}

// requireEarlierKeyFillEndsWithItsStepDone runs the migration of version, the next one of db, while a batch of the release
// before holds the step of table, and while that fill is about to begin its next batch. Each row of table loses its keys
// first, so that fill has work there.
func requireEarlierKeyFillEndsWithItsStepDone(t *testing.T, db *Store, table string, version int) {
	t.Helper()
	ctx := testwait.Context(t)
	_, keys := rowSecurityStoredProtection(t, db, table)
	if err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		return inReplicaRole(ctx, tx, `update `+table+` set `+strings.Join(keys, ` = null, `)+` = null`)
	}); err != nil {
		t.Fatal(err)
	}
	earlier := cloneRowSecurityClasses(RowSecurityClasses)
	entry := earlier[table]
	entry.Leaving = ""
	earlier[table] = entry
	fills := slices.DeleteFunc(earlier.keyFills(), func(fill keyFill) bool { return fill.table != table })
	if len(fills) != 1 {
		t.Fatalf("the key fill of the release before has %d steps for %s, want one", len(fills), table)
	}
	fill := holdKeyFillOf(t, db, earlier, fills)

	batch, _ := beginRowSecurityTransaction(t, ctx, db, pgx.TxOptions{})
	if _, err := batch.Exec(ctx, `update key_fills set next_block = 3, stale = 1, filled = 64, done_at = null where table_name = $1`, table); err != nil {
		t.Fatal(err)
	}
	migration := make(chan error, 1)
	go func() { migration <- db.MigrateThrough(context.WithoutCancel(ctx), version) }()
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
	requireStepOfFill(t, db, "after the migration behind a batch,", table, want)
	fill.release()
	if err := testwait.Receive(t, "the key fill of the release before", fill.ended); err != nil {
		t.Errorf("the key fill of the release before ends with %v", err)
	}
	requireStepOfFill(t, db, "after the next batch of the release before,", table, want)
}

func TestAnEarlierKeyFillAtThreadFollowsEndsWithItsStepDone(t *testing.T) {
	t.Parallel()
	db := openMigratedTestStore(t, migrationBefore(t, threadFollowsLeavesVersion))
	seedFollowedThreadToMove(t, db)
	requireEarlierKeyFillEndsWithItsStepDone(t, db, threadFollows, threadFollowsLeavesVersion)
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
