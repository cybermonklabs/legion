package store

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5/pgconn"
)

// The two migrations of a project's delivery-rank setting: the table project_rank_orders
// (rankOrderVersion), and the carry into it of what a database that ran that version's first text
// holds in projects.rank_order (rankOrderCarryVersion).
const (
	rankOrderVersion      = 20261201141645
	rankOrderCarryVersion = 20261206233626
)

// rankOrderFiles and rankOrderCarryFiles are the files of each of the two, as the embedded set
// names them, the forward migration first.
var (
	rankOrderFiles = []string{
		"migrations/20261201141645_project_rank_order.up.sql",
		"migrations/20261201141645_project_rank_order.census.sql",
	}
	rankOrderCarryFiles = []string{
		"migrations/20261206233626_project_rank_orders_carry.up.sql",
		"migrations/20261206233626_project_rank_orders_carry.census.sql",
	}
)

// rankOrderFirstText is the first text of 20261201141645, which added projects.rank_order, byte for
// byte as main held it before the file was edited in place. The runner accepts the row a database
// records of that text only while this tree's file of the version names the text's sha256 in its
// replaces line.
const rankOrderFirstText = "-- 20261201141645_project_rank_order.up.sql — the project's delivery-rank setting.\n" +
	"--\n" +
	"-- priority_first uses an issue's resolved priority, then its board rank.\n" +
	"-- board_rank_alone uses only its board rank. Dispatch reads null as priority_first.\n" +
	"-- No route writes the setting in this release.\n" +
	"--\n" +
	"-- The release before this one still inserts projects by naming its own columns.\n" +
	"-- Existing rows take null without a rewrite, and the check accepts null.\n" +
	"alter table projects\n" +
	"  add column rank_order text\n" +
	"  check (rank_order in ('priority_first', 'board_rank_alone'));\n"

// openBeforeTheRankOrderSetting returns a store on a database of the test's own as a release that
// does not hold this tree's two migrations of the setting left it. It applies every embedded
// migration but the carry's and, of rankOrderVersion, either none (first false), as production
// holds it, having never run that version though it ran versions after it, or the first text
// (first true, rankOrderFirstText), as a database that ran the column holds it. A test writes the
// rows that release wrote, then calls Migrate, as the next release's boot does. The store is a
// clone of the template at the version before rankOrderVersion (openMigratedTestStore), to which
// it applies that set. It fails t when the embedded set holds no file of the two migrations to
// leave out or replace, since a set made from it would not be the one that release ran.
func openBeforeTheRankOrderSetting(t *testing.T, first bool) *Store {
	t.Helper()
	set := migrationsThrough(t, latestVersion)
	both := slices.Concat(rankOrderFiles, rankOrderCarryFiles)
	for _, name := range both {
		if set[name] == nil {
			t.Fatalf("the embedded set holds no %s", name)
		}
	}
	leftOut := rankOrderCarryFiles
	if !first {
		leftOut = both
	}
	for _, name := range leftOut {
		delete(set, name)
	}
	if first {
		set[rankOrderFiles[0]] = &fstest.MapFile{Data: []byte(rankOrderFirstText)}
	}
	database := openMigratedTestStore(t, rankOrderVersion-1)
	if err := database.migrate(context.Background(), set); err != nil {
		t.Fatalf("migrate the database as the release before left it: %v", err)
	}
	return database
}

// oneBoardOrderVersion is the migration that widens projects.rank_order's check to take the value
// of the delivery-rank cutover (20261206234136_project_rank_order_one_board_order).
const oneBoardOrderVersion = 20261206234136

// projectRankOrders is every project's stored rank_order, key=value in key order, null for none.
func projectRankOrders(t *testing.T, store *Store) string {
	t.Helper()
	var stored string
	if err := store.Pool.QueryRow(context.Background(), `
		select coalesce(string_agg(key || '=' || coalesce(rank_order, 'null'), ',' order by key), '') from projects`).Scan(&stored); err != nil {
		t.Fatalf("read the projects' rank_order: %v", err)
	}
	return stored
}

// setRankOrder stores value in project's rank_order and answers the database's error.
func setRankOrder(store *Store, project, value string) error {
	_, err := store.Pool.Exec(context.Background(), `update projects set rank_order = $2 where key = $1`, project, value)
	return err
}

// requireRankOrderRefused fails t unless err is the refusal of projects' rank_order check.
func requireRankOrderRefused(t *testing.T, err error, what string) {
	t.Helper()
	var refusal *pgconn.PgError
	if !errors.As(err, &refusal) || refusal.Code != "23514" || refusal.ConstraintName != "projects_rank_order_check" {
		t.Fatalf("%s: %v, want SQLSTATE 23514 from projects_rank_order_check", what, err)
	}
}

// The migration keeps every project as the release before stored it, null, priority_first and
// board_rank_alone alike, and takes one_board_order from then on, which the table refused before
// it; any other value is still refused. Its census counts no row.
func TestTheOneBoardOrderMigrationKeepsEveryProjectAndTakesTheCutoversValue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, oneBoardOrderVersion-1)
	if _, err := store.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee, rank_order) values
		  ('ALONE', 'Board rank alone', 'alice', 'board_rank_alone'),
		  ('FIRST', 'Priority first', 'alice', 'priority_first'),
		  ('UNSET', 'No setting', 'alice', null)`); err != nil {
		t.Fatalf("store the projects as the release before holds them: %v", err)
	}
	requireRankOrderRefused(t, setRankOrder(store, "UNSET", "one_board_order"), "one_board_order before the migration")
	if got := censusCount(t, store, oneBoardOrderVersion); got != 0 {
		t.Fatalf("census = %d, want 0: the migration refuses and rewrites no row", got)
	}

	if err := store.migrate(ctx, migrationsThrough(t, oneBoardOrderVersion)); err != nil {
		t.Fatalf("migrate to %d: %v", oneBoardOrderVersion, err)
	}
	if got, want := projectRankOrders(t, store), "ALONE=board_rank_alone,FIRST=priority_first,UNSET=null"; got != want {
		t.Fatalf("after the migration the projects hold %q, want %q as stored before it", got, want)
	}
	if err := setRankOrder(store, "UNSET", "one_board_order"); err != nil {
		t.Fatalf("one_board_order after the migration: %v, want it stored", err)
	}
	requireRankOrderRefused(t, setRankOrder(store, "FIRST", "by_project"), "another value after the migration")
}

// The rollback script, run by hand after the cutover, gives the release before a database it ranks
// by board rank alone: the cutover's one_board_order is board_rank_alone again, a value the
// release before stored is kept, the column has no default, so a project created next holds none,
// and the check refuses one_board_order again. It deletes the migration's version row, so the next
// migrate widens the check again.
func TestTheOneBoardOrderDownMigrationRestoresTheReleaseBefore(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, oneBoardOrderVersion)
	if _, err := store.Pool.Exec(ctx, `
		alter table projects alter column rank_order set default 'one_board_order';
		insert into projects (key, name, default_assignee) values ('CUT', 'After the cutover', 'alice');
		insert into projects (key, name, default_assignee, rank_order) values ('FIRST', 'Priority first', 'alice', 'priority_first')`); err != nil {
		t.Fatalf("store the projects as the cutover leaves them: %v", err)
	}
	down, err := migrationFiles.ReadFile("migrations/20261206234136_project_rank_order_one_board_order.down.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Pool.Exec(ctx, string(down)); err != nil {
		t.Fatalf("run the down migration: %v", err)
	}

	if _, err := store.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('NEXT', 'Created after the rollback', 'alice')`); err != nil {
		t.Fatalf("create a project after the down migration: %v", err)
	}
	if got, want := projectRankOrders(t, store), "CUT=board_rank_alone,FIRST=priority_first,NEXT=null"; got != want {
		t.Fatalf("after the down migration the projects hold %q, want %q", got, want)
	}
	requireRankOrderRefused(t, setRankOrder(store, "NEXT", "one_board_order"), "one_board_order after the down migration")
	var recorded bool
	if err := store.Pool.QueryRow(ctx, `select exists (select from schema_migrations where version = $1)`, oneBoardOrderVersion).Scan(&recorded); err != nil {
		t.Fatalf("read whether %d is recorded: %v", oneBoardOrderVersion, err)
	}
	if recorded {
		t.Fatalf("schema_migrations still records %d after the down migration, so no boot would widen the check again", oneBoardOrderVersion)
	}

	if err := store.migrate(ctx, migrationsThrough(t, oneBoardOrderVersion)); err != nil {
		t.Fatalf("migrate to %d again: %v", oneBoardOrderVersion, err)
	}
	if err := setRankOrder(store, "NEXT", "one_board_order"); err != nil {
		t.Fatalf("one_board_order once the migration applied again: %v, want it stored", err)
	}
}
