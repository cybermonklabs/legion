package store

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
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
	if built, err := database.buildSearchIndexes(ctx, []SearchIndex{index}); err != nil || !slices.Equal(built, []string{index.Name}) {
		t.Fatalf("the next bm25 pass built %v (%v), want %s", built, err, index.Name)
	}
}

func TestABM25BuildKeepsItsTableAndTheFailedMigrationNamesIt(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openTestStore(t)
	index := searchIndexNamed(t, "search_items_bm25_comment")
	otherTaskExec(t, database, "drop index "+index.Name)
	release, _ := holdSnapshot(t, database)
	answered := make(chan searchBuildAnswer, 1)
	go func() {
		built, err := database.buildSearchIndexes(ctx, []SearchIndex{index})
		answered <- searchBuildAnswer{built, err}
	}()
	pid := awaitIndexBuildPhase(t, database, index.Name, "waiting for old snapshots")
	migrations, err := extendedMigrations(fstest.MapFS{"29991231000999_bm25.up.sql": {Data: []byte("alter table search_items add column bm25_give_way_test integer")}})
	if err != nil {
		t.Fatal(err)
	}
	migrating := database.onBounds(database.clk(), 200*time.Millisecond, time.Minute)
	migrating.locking.RetryBudget = time.Second
	_, err = migrating.applyPending(ctx, migrations, func(int) bool { return true })
	if err == nil {
		t.Fatal("the migration applied while the bm25 build held search_items")
	}
	for _, want := range []string{"migration 29991231000999", "could not lock", "search_items", "the bm25 index", index.Name, "nothing can end that build", "The running version goes on serving", "Start the release again"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the failed migration = %v; want %q", err, want)
		}
	}
	select {
	case answer := <-answered:
		t.Fatalf("the bm25 build ended early: %+v", answer)
	default:
	}
	if builds := indexBuilds(t, database, index.Name); builds[pid] != "waiting for old snapshots" {
		t.Fatalf("the bm25 build is %v, want the original backend %d still building", builds, pid)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
	if answer := testwait.Receive(t, "the uncancelled bm25 build", answered); answer.err != nil || !slices.Contains(answer.built, index.Name) {
		t.Fatalf("the bm25 build answered %+v, want its index built", answer)
	}
}
