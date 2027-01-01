//go:build testhooks

package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestASearchBuildGivesWayToAMigrationOfItsTable(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openTestStore(t)
	index := searchIndexNamed(t, "search_items_kind_written_at")
	otherTaskExec(t, database, "drop index "+index.Name)
	release, _ := holdSnapshot(t, database)
	answered := make(chan searchBuildAnswer, 1)
	go func() {
		built, err := database.buildSearchIndexes(ctx, []SearchIndex{index})
		answered <- searchBuildAnswer{built, err}
	}()
	awaitIndexBuildPhase(t, database, index.Name, "waiting for old snapshots")
	migrateBesideOtherTask(t, database, "alter table search_items add column give_way_test integer")
	answer := testwait.Receive(t, "the search build to give way", answered)
	if !errors.Is(answer.err, ErrIndexBuildGaveWay) || !ReadSQLState(answer.err).Is(pgerrcode.QueryCanceled) || len(answer.built) != 0 {
		t.Fatalf("the cancelled pass built %v (%v), want nothing and SQLSTATE 57014", answer.built, answer.err)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
	if built, err := database.buildSearchIndexes(ctx, []SearchIndex{index}); err != nil || !slices.Equal(built, []SearchIndexBuildResult{{Name: index.Name, Outcome: SearchIndexBuilt}}) {
		t.Fatalf("the next search pass built %v (%v), want %s", built, err, index.Name)
	}
}

func TestAMeaningVectorBuildGivesWayToAMigrationOfItsTable(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openLabelTestStore(t)
	if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	otherTaskExec(t, database, "update meaning_vectors_fill set done = true, paused = false, requires_backup = false")
	release, _ := holdSnapshot(t, database)
	answered := make(chan error, 1)
	go func() {
		_, err := database.BuildMeaningVectorIndexes(ctx, GraphBuildBudget{})
		answered <- err
	}()
	graph := MeaningGraphName("meaning_vectors_p_labl", MeaningGraphKinds[0].Key)
	awaitIndexBuildPhase(t, database, graph, "waiting for old snapshots")
	migrateBesideOtherTask(t, database, "alter table meaning_vectors add column give_way_test integer")
	err := testwait.Receive(t, "the meaning-vector build to give way", answered)
	if !errors.Is(err, ErrIndexBuildGaveWay) || !ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
		t.Fatalf("the cancelled vector pass = %v, want SQLSTATE 57014", err)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
	if built, err := database.BuildMeaningVectorIndexes(ctx, GraphBuildBudget{}); err != nil || len(built) != len(MeaningGraphKinds) || !slices.Contains(built, graph) {
		t.Fatalf("the next vector pass built %v (%v), want LABL's %d graphs", built, err, len(MeaningGraphKinds))
	}
}

func TestARetirementDropGivesWayToAMigrationOfItsTable(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openTestStore(t)
	otherTaskExec(t, database, "create table give_way_retired (k integer); create index give_way_retired_k on give_way_retired (k)")
	database.retired = []retiredIndex{{schema: "public", table: "give_way_retired", name: "give_way_retired_k"}}
	holder := connectForTest(t, ctx, database)
	otherTaskConnExec(t, holder, "begin; savepoint held; select from give_way_retired limit 1")
	answered := make(chan error, 1)
	go func() {
		_, err := database.RetireIndexes(ctx)
		answered <- err
	}()
	testwait.UntilBeforeAnswer(t, "the retirement drop to hold its table and wait on the reader", "RetireIndexes", answered, func() (bool, bool) {
		var waits bool
		err := database.Pool.QueryRow(ctx, `select exists (select from pg_locks h join pg_locks w on w.pid = h.pid
			where h.database = (select oid from pg_database where datname = current_database())
			and h.relation = 'give_way_retired'::regclass and h.granted and h.mode = 'ShareUpdateExclusiveLock'
			and w.locktype = 'virtualxid' and not w.granted)`).Scan(&waits)
		if err != nil {
			t.Fatal(err)
		}
		return waits, waits
	})
	otherTaskConnExec(t, holder, "rollback to savepoint held")
	migrateBesideOtherTask(t, database, "alter table give_way_retired add column give_way_test integer")
	err := testwait.Receive(t, "the retirement drop to give way", answered)
	if !errors.Is(err, ErrIndexBuildGaveWay) || !ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
		t.Fatalf("the cancelled retirement = %v, want SQLSTATE 57014", err)
	}
	otherTaskConnExec(t, holder, "rollback")
	if _, err := database.RetireIndexes(ctx); err != nil {
		t.Fatalf("the next retirement pass: %v", err)
	}
	if _, _, found := indexValidity(t, database, "give_way_retired_k"); found {
		t.Fatal("the retired index still stands after the next pass")
	}
}

func TestARetirementAtItsOwnStatementBoundDoesNotGiveWay(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openTestStore(t)
	otherTaskExec(t, database, "create table give_way_bounded_retired (k integer); create index give_way_bounded_retired_k on give_way_bounded_retired (k)")
	database.retired = []retiredIndex{{schema: "public", table: "give_way_bounded_retired", name: "give_way_bounded_retired_k"}}
	usual := database.locking.StatementTimeout
	database.locking.StatementTimeout = 100 * time.Millisecond
	database.locking.IndexBuildTimeout = 10 * time.Second
	holder := connectForTest(t, ctx, database)
	otherTaskConnExec(t, holder, "begin; select from give_way_bounded_retired limit 1")
	dropped, err := database.RetireIndexes(ctx)
	if !ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
		t.Fatalf("the bounded retirement dropped %v (%v), want SQLSTATE 57014", dropped, err)
	}
	if errors.Is(err, ErrIndexBuildGaveWay) {
		t.Fatalf("the retirement's own bound was hidden as give-way: %v", err)
	}
	otherTaskConnExec(t, holder, "rollback")
	database.locking.StatementTimeout = usual
	if _, err := database.RetireIndexes(ctx); err != nil {
		t.Fatalf("the next retirement after the old transaction ended: %v", err)
	}
	if _, _, found := indexValidity(t, database, "give_way_bounded_retired_k"); found {
		t.Fatal("the retired index still stands after the next pass")
	}
}

func migrateBesideOtherTask(t *testing.T, database *Store, statement string) {
	t.Helper()
	migrateBesideOtherTaskAt(t, database, 29991231000999, statement)
}

func migrateBesideOtherTaskAt(t *testing.T, database *Store, version int, statement string) {
	t.Helper()
	migrations, err := extendedMigrations(fstest.MapFS{fmt.Sprintf("%d_give_way.up.sql", version): {Data: []byte(statement)}})
	if err != nil {
		t.Fatal(err)
	}
	migrating := boundedCopy(database, database.clk(), 5*time.Second, time.Minute)
	migrating.locking.RetryBudget = 10 * time.Second
	started := time.Now()
	if err := migrating.migrateSet(context.Background(), func() ([]pgmigrate.Migration, error) { return migrations, nil }, version); err != nil {
		t.Fatalf("migrate beside the background task = %v after %s, want nil inside the runner's bounds", err, time.Since(started))
	}
}

func otherTaskExec(t *testing.T, database *Store, statement string) {
	t.Helper()
	if _, err := database.Pool.Exec(testwait.Context(t), statement); err != nil {
		t.Fatal(err)
	}
}

func otherTaskConnExec(t *testing.T, conn *pgx.Conn, statement string) {
	t.Helper()
	if _, err := conn.Exec(testwait.Context(t), statement); err != nil {
		t.Fatal(err)
	}
}
