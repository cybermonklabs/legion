//go:build testhooks

package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const testMigrationRunKey int64 = 0x4d49475241544553

func TestAMigrationRunHoldsItsOwnSharedKeyThroughItsRetryPause(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database, _ := openStepTestStore(t)
	files := fstest.MapFS{"migrations/0001_t.up.sql": {Data: []byte("create table t (k integer)")}}
	if err := database.MigrateSet(ctx, files); err != nil {
		t.Fatal(err)
	}
	release := lockTable(t, database, "t", "share update exclusive")
	files["migrations/0002_t.up.sql"] = &fstest.MapFile{Data: []byte("alter table t add column n integer")}
	database.locking.Timeout = 200 * time.Millisecond
	database.locking.RetryBudget = 10 * time.Second
	answered := make(chan error, 1)
	go func() { answered <- database.MigrateSet(ctx, files) }()
	var keyPID uint32
	testwait.UntilBeforeAnswer(t, "the run to keep its shared key while no migration holds its key", "MigrateSet", answered, func() (uint32, bool) {
		err := database.Pool.QueryRow(ctx, `select k.pid from pg_locks k
			where k.database = (select oid from pg_database where datname = current_database())
			and `+pgmigrate.AdvisoryKeyHeld("k", "$1")+` and k.mode = 'ShareLock'
			and not exists (select from pg_locks m where m.database = k.database and `+pgmigrate.AdvisoryKeyHeld("m", "$2")+`)`,
			testMigrationRunKey, migrationLockKey).Scan(&keyPID)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			t.Fatal(err)
		}
		return keyPID, err == nil
	})
	if err := release(); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the migration run after its holder ends", answered); err != nil {
		t.Fatal(err)
	}
	if !keyFree(t, connectForTest(t, ctx, database), testMigrationRunKey) {
		t.Fatal("the migration run's shared key is still held after the run returns")
	}
}

func TestABM25BuildDefersToAMigrationRunBeforeEveryStatement(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openTestStore(t)
	index := searchIndexNamed(t, "search_items_bm25_comment")
	otherTaskExec(t, database, "drop index "+index.Name)
	free := holdKey(t, database, testMigrationRunKey, true)
	if built, err := database.buildSearchIndexes(ctx, []SearchIndex{index}); !errors.Is(err, ErrIndexBuildDeferred) || len(built) != 0 {
		t.Fatalf("the bm25 pass beside a migration run = %v, %v; want nothing built and ErrIndexBuildDeferred", built, err)
	}
	if _, _, found := indexValidity(t, database, index.Name); found {
		t.Fatal("the bm25 index stands while a migration run holds its key")
	}
	free()
	if built, err := database.buildSearchIndexes(ctx, []SearchIndex{index}); err != nil || !slices.Equal(built, []SearchIndexBuildResult{{Name: index.Name, Outcome: SearchIndexBuilt}}) {
		t.Fatalf("the next bm25 pass built %v (%v), want %s", built, err, index.Name)
	}
}

func TestABM25BuildDefersToASessionThatWaitsForItsTable(t *testing.T) {
	t.Parallel()
	const bm25 = "search_items_bm25_comment"
	ctx := testwait.Context(t)
	database := openTestStore(t)
	otherTaskExec(t, database, "drop index "+bm25)
	release := lockTable(t, database, "search_items", "row exclusive")
	waiter := connectForTest(t, ctx, database)
	locked := make(chan error, 1)
	go func() {
		_, err := waiter.Exec(ctx, "begin; set local lock_timeout = 0; lock table search_items in share row exclusive mode")
		locked <- err
	}()
	testwait.Until(t, "the waiter to wait for search_items", func() (bool, bool) {
		var waits bool
		if err := database.Pool.QueryRow(ctx, `select exists (select from pg_locks where not granted and relation = 'search_items'::regclass
			and database = (select oid from pg_database where datname = current_database()))`).Scan(&waits); err != nil {
			t.Fatal(err)
		}
		return waits, waits
	})
	bounded, stop := context.WithTimeout(ctx, 20*time.Second)
	built, err := database.buildSearchIndexes(bounded, []SearchIndex{searchIndexNamed(t, bm25)})
	stop()
	if _, _, found := indexValidity(t, database, bm25); found || len(built) != 0 || !errors.Is(err, ErrIndexBuildDeferred) {
		t.Errorf("beside a session that waits for search_items without the run's key, the pass built %v (%v), and %s stands: %t; want its build deferred", built, err, bm25, found)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the waiter's lock", locked); err != nil {
		t.Fatal(err)
	}
	otherTaskConnExec(t, waiter, "rollback")
	if built, err := database.buildSearchIndexes(ctx, []SearchIndex{searchIndexNamed(t, bm25)}); err != nil || !slices.Equal(built, []SearchIndexBuildResult{{Name: bm25, Outcome: SearchIndexBuilt}}) {
		t.Errorf("the next pass built %v (%v), want %s", built, err, bm25)
	}
}

func TestABM25BuildKeepsItsTableAndTheFailedMigrationNamesIt(t *testing.T) {
	t.Parallel()
	const comments, asks = "search_items_bm25_comment", "search_items_bm25_ask"
	for _, row := range []struct {
		name     string
		before   []string
		building string
		owed     []string
	}{
		{name: "a missing index", before: []string{"drop index " + comments}, building: comments},
		{
			name: "a replacement beside another index of an earlier definition",
			before: []string{
				"drop index " + comments, "create index " + comments + " on search_items (id)",
				"drop index " + asks, "create index " + asks + " on search_items (id)",
			},
			building: searchIndexNext(comments),
			owed:     []string{asks},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := openTestStore(t)
			for _, statement := range row.before {
				otherTaskExec(t, database, statement)
			}
			release, _ := holdSnapshot(t, database)
			answered := make(chan searchBuildAnswer, 1)
			go func() {
				built, err := database.buildSearchIndexes(ctx, []SearchIndex{searchIndexNamed(t, comments)})
				answered <- searchBuildAnswer{built, err}
			}()
			pid := awaitIndexBuildPhase(t, database, row.building, "waiting for old snapshots")
			var application string
			if err := database.Pool.QueryRow(ctx, "select application_name from pg_stat_activity where pid = $1", pid).Scan(&application); err != nil || application != SearchBM25BuildApplication {
				t.Fatalf("the bm25 build runs under %q (%v), want %q", application, err, SearchBM25BuildApplication)
			}
			migrations, err := extendedMigrations(fstest.MapFS{"29991231000999_bm25.up.sql": {Data: []byte("alter table search_items add column bm25_give_way_test integer")}})
			if err != nil {
				t.Fatal(err)
			}
			migrating := boundedCopy(database, database.clk(), 2*time.Second, time.Minute)
			migrating.locking.RetryBudget = 2 * time.Second
			_, err = migrating.applyPending(ctx, migrations, func(int) bool { return true })
			holds, ok := errors.AsType[*BM25BuildHoldsTableError](err)
			if !ok {
				t.Fatalf("the migration beside the bm25 build = %v, want a *BM25BuildHoldsTableError", err)
			}
			if holds.Version != 29991231000999 || holds.Table != "search_items" || holds.Index != row.building || holds.PID != uint32(pid) || !slices.Equal(holds.Owed, row.owed) {
				t.Errorf("the failed migration names %+v; want version 29991231000999, search_items, %s, pid %d and still owed %q", holds, row.building, pid, row.owed)
			}
			select {
			case answer := <-answered:
				t.Fatalf("the bm25 build ended early: %+v", answer)
			default:
			}
			if builds := indexBuilds(t, database, row.building); builds[pid] != "waiting for old snapshots" {
				t.Fatalf("the bm25 build is %v, want the original backend %d still building", builds, pid)
			}
			if err := release(); err != nil {
				t.Fatal(err)
			}
			want := []SearchIndexBuildResult{{Name: comments, Outcome: SearchIndexBuilt}}
			if answer := testwait.Receive(t, "the uncancelled bm25 build", answered); answer.err != nil || !slices.Equal(answer.built, want) {
				t.Fatalf("the bm25 build answered %+v, want %+v", answer, want)
			}
		})
	}
}

//nolint:paralleltest // it swaps the default logger (captureLogs) to read the run's line.
func TestAMigrationRunGoesOnWhereItCannotHoldItsSharedKey(t *testing.T) {
	ctx := testwait.Context(t)
	database, _ := openStepTestStore(t)
	free := holdKey(t, database, testMigrationRunKey, false)
	defer free()
	database.locking.Timeout = 200 * time.Millisecond
	logs := captureLogs(t)
	if err := database.MigrateSet(ctx, fstest.MapFS{"migrations/0001_t.up.sql": {Data: []byte("create table t (k integer)")}}); err != nil {
		t.Fatalf("the run beside a session that holds its shared key: %v", err)
	}
	var stands bool
	if err := database.Pool.QueryRow(ctx, "select to_regclass('t') is not null").Scan(&stands); err != nil || !stands {
		t.Fatalf("the migration's table stands: %t, %v", stands, err)
	}
	if text := logs.String(); !strings.Contains(text, `level=WARN msg="dispatch: could not hold the migration run's key`) {
		t.Errorf("the run logs no WARN line about its key:\n%s", text)
	}
}

func TestASearchBuildAfterABM25BuildOfItsPassGivesWay(t *testing.T) {
	t.Parallel()
	const bm25, plain = "search_items_bm25_comment", "search_items_kind_written_at"
	ctx := testwait.Context(t)
	database := openTestStore(t)
	otherTaskExec(t, database, "drop index "+bm25)
	otherTaskExec(t, database, "drop index "+plain)
	held := make(chan func() error, 1)
	database.searchIndexHooks.afterStatement = func(_ context.Context, statement string) error {
		if strings.Contains(statement, bm25) && len(held) == 0 {
			release, _ := holdSnapshot(t, database)
			held <- release
		}
		return nil
	}
	answered := make(chan searchBuildAnswer, 1)
	go func() {
		built, err := database.buildSearchIndexes(ctx, []SearchIndex{searchIndexNamed(t, bm25), searchIndexNamed(t, plain)})
		answered <- searchBuildAnswer{built, err}
	}()
	awaitIndexBuildPhase(t, database, plain, "waiting for old snapshots")
	release := testwait.Receive(t, "the snapshot taken after the bm25 build", held)
	migrateBesideOtherTask(t, database, "alter table search_items add column give_way_test integer")
	answer := testwait.Receive(t, "the second build to give way", answered)
	if !errors.Is(answer.err, ErrIndexBuildGaveWay) || !slices.Equal(answer.built, []SearchIndexBuildResult{{Name: bm25, Outcome: SearchIndexBuilt}}) {
		t.Fatalf("the pass built %v (%v); want %s built and the second build given way", answer.built, answer.err, bm25)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
	if built, err := database.buildSearchIndexes(ctx, []SearchIndex{searchIndexNamed(t, plain)}); err != nil || len(built) != 1 {
		t.Fatalf("the next pass built %v (%v), want %s", built, err, plain)
	}
}

func TestTheDropOfABM25LeftoverGivesWay(t *testing.T) {
	t.Parallel()
	const bm25 = "search_items_bm25_comment"
	ctx := testwait.Context(t)
	database := openTestStore(t)
	otherTaskExec(t, database, "update pg_index set indisvalid = false where indexrelid = '"+bm25+"'::regclass")
	holder := connectForTest(t, ctx, database)
	otherTaskConnExec(t, holder, "begin; savepoint held; select from search_items limit 1")
	pass := func() ([]SearchIndexBuildResult, error) {
		return database.buildSearchIndexes(ctx, []SearchIndex{searchIndexNamed(t, bm25)})
	}
	answered := make(chan searchBuildAnswer, 1)
	go func() {
		built, err := pass()
		answered <- searchBuildAnswer{built, err}
	}()
	testwait.UntilBeforeAnswer(t, "the leftover's drop to hold its table and wait for the reader", "buildSearchIndexes", answered, func() (bool, bool) {
		var waits bool
		if err := database.Pool.QueryRow(ctx, `select exists (select from pg_locks h join pg_locks w on w.pid = h.pid
			where h.database = (select oid from pg_database where datname = current_database())
			and h.relation = 'search_items'::regclass and h.granted and h.mode = 'ShareUpdateExclusiveLock'
			and w.locktype = 'virtualxid' and not w.granted)`).Scan(&waits); err != nil {
			t.Fatal(err)
		}
		return waits, waits
	})
	otherTaskConnExec(t, holder, "rollback to savepoint held")
	migrateBesideOtherTask(t, database, "alter table search_items add column give_way_test integer")
	if answer := testwait.Receive(t, "the drop to give way", answered); !errors.Is(answer.err, ErrIndexBuildGaveWay) || len(answer.built) != 0 {
		t.Fatalf("the pass built %v (%v); want its drop given way", answer.built, answer.err)
	}
	otherTaskConnExec(t, holder, "rollback")
	if built, err := pass(); err != nil || len(built) != 1 {
		t.Fatalf("the next pass built %v (%v), want %s", built, err, bm25)
	}
	if _, valid, found := indexValidity(t, database, bm25); !found || !valid {
		t.Fatalf("after the next pass %s stands: %t, valid: %t", bm25, found, valid)
	}
}
