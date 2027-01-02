//go:build testhooks

package store

import (
	"maps"
	"math"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/testwait"
)

const leavingVersion = 20270102072400

func readWholeRows(t *testing.T, database *Store, table string) string {
	t.Helper()
	var rows string
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(jsonb_agg(to_jsonb(t) order by to_jsonb(t)::text)::text, 'no row') from `+table+` t`).Scan(&rows); err != nil {
		t.Fatalf("read the rows of %s: %v", table, err)
	}
	return rows
}

// TestTwoTablesLeaveTheKeyFill gives the two tables other names, so a trigger or a batch that still uses one fails.
func TestTwoTablesLeaveTheKeyFill(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, leavingVersion)
	seedLeavingRows(t, database)
	followers, events := readWholeRows(t, database, "ask_followers"), readWholeRows(t, database, "going_events")
	changeRow(t, database, `alter table ask_followers rename to ask_followers_gone`)
	changeRow(t, database, `alter table going_events rename to going_events_gone`)
	requireUntouched := func(when string) {
		t.Helper()
		if now := readWholeRows(t, database, "ask_followers_gone"); now != followers {
			t.Errorf("%s the follower reads %s, want %s as before", when, now, followers)
		}
		if now := readWholeRows(t, database, "going_events_gone"); now != events {
			t.Errorf("%s the short answer reads %s, want %s as before", when, now, events)
		}
	}

	facts.LetRowsDiffer(t, database.Pool)
	for _, move := range []string{
		`update artifacts set project_key = 'BETA' where id = '` + leavingDocument + `'`,
		`update comments set issue_key = 'BETA-1' where id = '` + leavingComment + `'`,
		`update messages set issue_key = 'BETA-1' where id = '` + leavingMessage + `'`,
		`update asks set issue_key = 'BETA-1' where id = '` + leavingQuestion + `'`,
	} {
		if _, err := database.Pool.Exec(t.Context(), move); err != nil {
			t.Errorf("%s: %v", move, err)
		}
	}
	var moved string
	facts.RowWithoutFacts(t, database.Pool, &moved, `update going_requests set project = 'BETA' where id = $1 returning project_key`, leavingRequest)
	wantLeavingProjects(t, database, "after the moves", map[string]string{"user_ask_snooze": "BETA", "going_request_sources": "BETA"})
	requireUntouched("after the moves")

	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		return inReplicaRole(t.Context(), tx,
			`update asks set project_key = null`, `update user_ask_snooze set project_key = null`,
			`update going_requests set project_key = null`, `update going_request_sources set project_key = null`)
	}); err != nil {
		t.Fatal(err)
	}
	fillRowSecurityKeys(t, database)
	wantLeavingProjects(t, database, "after the key fill", map[string]string{"user_ask_snooze": "BETA", "going_request_sources": "BETA"})
	requireUntouched("after the key fill")
}

type leavingMark struct {
	next, stale, filled int64
	started, done       string
}

func readLeavingMarks(t *testing.T, database *Store) map[string]leavingMark {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select table_name, next_block, stale, filled, case when started_at = done_at then 'with its end' else coalesce(started_at at time zone 'UTC', 'infinity')::text end,
		case when done_at is null then 'open' when done_at < '2026-12-31' then 'done before' else 'done' end
		from key_fills where table_name = any($1)`, outOfTheFill)
	if err != nil {
		t.Fatal(err)
	}
	marks := map[string]leavingMark{}
	var table string
	var mark leavingMark
	if _, err := pgx.ForEachRow(rows, []any{&table, &mark.next, &mark.stale, &mark.filled, &mark.started, &mark.done}, func() error {
		marks[table] = mark
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return marks
}

// TestTheStepsOfTwoTablesAreDoneWhereverTheFillStood: another session holds both tables while the migration runs, so a
// migration that locks one of them would not end.
func TestTheStepsOfTwoTablesAreDoneWhereverTheFillStood(t *testing.T) {
	t.Parallel()
	const begun = "2026-12-20 10:00:00"
	for _, stand := range []struct {
		name, before string
		want         map[string]leavingMark
	}{
		{name: "no step is named", want: map[string]leavingMark{
			"ask_followers": {started: "with its end", done: "done"}, "going_events": {started: "with its end", done: "done"}}},
		{name: "both are named", before: `insert into key_fills (table_name) values ('ask_followers'), ('going_events')`, want: map[string]leavingMark{
			"ask_followers": {started: "with its end", done: "done"}, "going_events": {started: "with its end", done: "done"}}},
		{name: "one has begun and one is done", before: `insert into key_fills (table_name, next_block, stale, filled, started_at, done_at) values
			('ask_followers', 7, 2, 5, '` + begun + `Z', null), ('going_events', 3, 0, 4, '` + begun + `Z', '2026-12-21 10:00:00Z')`, want: map[string]leavingMark{
			"ask_followers": {0, 0, 5, begun, "done"}, "going_events": {0, 0, 4, begun, "done before"}}},
	} {
		t.Run(stand.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			before := migrationBefore(t, leavingVersion)
			database := openMigratedTestStore(t, before)
			if stand.before != "" {
				changeRow(t, database, stand.before)
			}
			holder, _ := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			if _, err := holder.Exec(ctx, `lock table ask_followers, going_events in access exclusive mode`); err != nil {
				t.Fatal(err)
			}
			migrateAbove(t, database, before, leavingVersion)
			if marks := readLeavingMarks(t, database); !maps.Equal(marks, stand.want) {
				t.Errorf("after the migration the steps read %v, want %v", marks, stand.want)
			}
			changeRow(t, database, `insert into key_fills (table_name) values ('ask_followers'), ('going_events') on conflict (table_name) do nothing`)
			if marks := readLeavingMarks(t, database); !maps.Equal(marks, stand.want) {
				t.Errorf("after an older server named its steps they read %v, want %v", marks, stand.want)
			}
		})
	}
}

// TestTheStepsOfTwoTablesStayDoneWhileTheTablesStand: a migration opens steps of the command bar's tables again, and no
// server of this release would end the step of going_events after that. Another one refuses while the step of
// answer_agreements is open, a table that has a new name after it.
func TestTheStepsOfTwoTablesStayDoneWhileTheTablesStand(t *testing.T) {
	t.Parallel()
	before := migrationBefore(t, 20270101150100)
	database := openMigratedTestStore(t, before)
	tables := append(slices.Clone(outOfTheFill), "answer_agreements")
	for _, fill := range rowSecurityKeyFills() {
		tables = append(tables, fill.table)
	}
	changeRow(t, database, `insert into key_fills (table_name, started_at, done_at)
		select distinct name, '2026-12-20 10:00:00Z'::timestamptz, '2026-12-21 10:00:00Z'::timestamptz from unnest($1::text[]) ended (name) where to_regclass('public.' || name) is not null
		on conflict (table_name) do update set started_at = excluded.started_at, done_at = excluded.done_at`, tables)
	migrateAbove(t, database, before, leavingVersion)
	var open []string
	if err := database.Pool.QueryRow(t.Context(), `select array_agg(table_name order by table_name) filter (where done_at is null) from key_fills`).Scan(&open); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(open, "going_requests") {
		t.Errorf("control: after the migrations the open steps are %v, want going_requests among them", open)
	}
	for _, table := range outOfTheFill {
		if slices.Contains(open, table) {
			t.Errorf("after the migrations the step of %s is open, want it done", table)
		}
	}
}

// TestAStepOfADroppedTableKeepsNoKeyFillOpen runs what the guide "Running Dispatch" gives for the time after a restore.
func TestAStepOfADroppedTableKeepsNoKeyFillOpen(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openMigratedTestStore(t, leavingVersion)
	if marks := readLeavingMarks(t, database); len(marks) != len(outOfTheFill) {
		t.Fatalf("control: before the drop key_fills holds the steps %v, want one for each of %q", marks, outOfTheFill)
	}
	migrateAbove(t, database, leavingVersion, math.MaxInt)
	if marks := readLeavingMarks(t, database); len(marks) != 0 {
		t.Errorf("after the drop key_fills holds the steps %v, want none of a table that is gone", marks)
	}
	fillRowSecurityKeys(t, database)
	changeRow(t, database, `update key_fills set next_block = 0, stale = 0, done_at = null`)
	if left, err := keyFillsLeft(ctx, database.Pool); err != nil || len(left) == 0 {
		t.Fatalf("control: after the restore the key fill has %q left (%v), want its steps", left, err)
	}
	fillRowSecurityKeys(t, database)
	changeRow(t, database, `insert into key_fills (table_name) select unnest($1::text[])`, outOfTheFill)
	if err := database.fillKeys(ctx, discardLog, RowSecurityClasses, rowSecurityKeyFills()); err != nil {
		t.Fatal(err)
	}
	if left, err := keyFillsLeft(ctx, database.Pool); err != nil || len(left) != len(outOfTheFill) {
		t.Errorf("control: with the rows of the dropped tables the key fill has %q left (%v), want the steps of both", left, err)
	}
}

// TestTheDownFileGivesTwoTablesBackToTheKeyFill ends with the key fill of the release before, which has a step for both.
func TestTheDownFileGivesTwoTablesBackToTheKeyFill(t *testing.T) {
	t.Parallel()
	const (
		down = "20270102072400_key_fill_leaves_followers_and_frames.down.sql"
		late = "98000000-0000-4000-8000-000000000006"
		move = `update asks set issue_key = $2 where id = $1`
	)
	ctx := testwait.Context(t)
	database := openMigratedTestStore(t, leavingVersion)
	seedLeavingRows(t, database)
	changeRow(t, database, `insert into asks (id, issue_key, author, question) values ($1, 'ALPHA-1', '{"kind":"user","id":"carol"}', 'And this one?')`, late)
	followInBothPlaces(t, database, late)
	facts.LetRowsDiffer(t, database.Pool)
	projectOf := func(question string) (project string) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, `select project_key from ask_followers where ask_id = $1`, question).Scan(&project); err != nil {
			t.Fatal(err)
		}
		return project
	}
	changeRow(t, database, `update key_fills set next_block = 7, stale = 2, filled = 5, started_at = '2026-12-20 10:00:00Z' where table_name = any($1)`, outOfTheFill)
	changeRow(t, database, move, leavingQuestion, "BETA-1")
	if project := projectOf(leavingQuestion); project != "ALPHA" {
		t.Fatalf("under the migration a question's move gives its follower %s, want ALPHA as before", project)
	}

	moving, _ := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	if _, err := moving.Exec(ctx, move, late, "BETA-1"); err != nil {
		t.Fatal(err)
	}
	if err := runDownFile(ctx, connectForTest(t, ctx, database), down, readMigrationText(t, down)); err != nil {
		t.Fatal(err)
	}
	if err := moving.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if project := projectOf(leavingQuestion); project != "BETA" {
		t.Errorf("after the down file the follower of the moved question holds %s, want BETA", project)
	}
	if project := projectOf(late); project != "ALPHA" {
		t.Errorf("control: the follower of a question that moved meanwhile holds %s, want ALPHA until the update runs again", project)
	}
	changeRow(t, database, followersTakeTheirKeys)
	if project := projectOf(late); project != "BETA" {
		t.Errorf("after the second update the follower of a question that moved meanwhile holds %s, want BETA", project)
	}
	opened := leavingMark{filled: 5, started: "2026-12-20 10:00:00", done: "open"}
	if marks, want := readLeavingMarks(t, database), map[string]leavingMark{"ask_followers": opened, "going_events": opened}; !maps.Equal(marks, want) {
		t.Errorf("after the down file the steps read %v, want %v", marks, want)
	}

	changeRow(t, database, move, leavingQuestion, "ALPHA-1")
	if project := projectOf(leavingQuestion); project != "ALPHA" {
		t.Errorf("after the down file a question's move gives its follower %s, want ALPHA", project)
	}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		return inReplicaRole(ctx, tx, `update ask_followers set project_key = null`, `update going_events set project_key = null`)
	}); err != nil {
		t.Fatal(err)
	}
	earlier := beforeDroppedCopies(RowSecurityClasses)
	for _, name := range outOfTheFill {
		table := earlier[name]
		table.Leaving = ""
		earlier[name] = table
	}
	if err := database.fillKeys(ctx, discardLog, earlier, earlier.keyFills()); err != nil {
		t.Fatalf("the key fill of the release before: %v", err)
	}
	wantLeavingProjects(t, database, "after the key fill of the release before", map[string]string{"ask_followers": "ALPHA BETA", "going_events": "ALPHA"})
}
