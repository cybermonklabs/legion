//go:build testhooks

package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/testwait"
)

func (p partitionedProject) graph(kind MeaningGraphKind) string {
	return MeaningGraphName(p.partition, kind.Key)
}

func (p partitionedProject) turn(t *testing.T, kind MeaningGraphKind) error {
	t.Helper()
	_, err := p.db.runMeaningGraphBuilds(t.Context(), GraphBuildBudget{},
		awaiting(MeaningGraphBuild{Project: p.key, Partition: p.partition, Kind: kind, Index: meaningGraphIndexBuild(p.partition, kind)}))
	return err
}

func (p partitionedProject) heldTurns(t *testing.T) {
	t.Helper()
	for _, kind := range MeaningGraphKinds {
		if err := p.turn(t, kind); !errors.Is(err, ErrIndexBuildDeferred) {
			t.Fatalf("the turn of %s beside the owed job's key = %v, want ErrIndexBuildDeferred", p.graph(kind), err)
		}
		if row := firstTryRow(t, p.db, p.graph(kind)); row.version != 0 || row.table != p.partition {
			t.Fatalf("the first try of %s = %+v, want version 0 on %s", p.graph(kind), row, p.partition)
		}
	}
}

func (p partitionedProject) requireNoFirstTries(t *testing.T) {
	t.Helper()
	for _, kind := range MeaningGraphKinds {
		requireNoFirstTry(t, p.db, p.graph(kind))
	}
}

func (p partitionedProject) passBesideTheOwedJob(t *testing.T) {
	t.Helper()
	if _, err := p.db.BuildMeaningVectorIndexes(t.Context(), GraphBuildBudget{}); !errors.Is(err, ErrIndexBuildDeferred) {
		t.Fatalf("the pass beside the owed job's key = %v, want ErrIndexBuildDeferred", err)
	}
}

func (p partitionedProject) recordFirstTry(t *testing.T) (recorded bool) {
	t.Helper()
	recorded, err := p.db.recordMeaningGraphFirstTry(t.Context(), p.key, p.partition, p.graph(MeaningGraphKinds[0]))
	if err != nil {
		t.Fatal(err)
	}
	return recorded
}

func partitionAwaitingItsGraph(t *testing.T) (p partitionedProject, free func()) {
	t.Helper()
	db := openLabelTestStore(t)
	p = seedPartitionedProject(t, db, "SECR", 2)
	if err := db.EnsureMeaningVectorPartitions(t.Context()); err != nil {
		t.Fatal(err)
	}
	readyMeaningFill(t, t.Context(), db)
	return p, holdKey(t, db, OwedIndexLockKey, false)
}

func TestAHiddenProjectsPartitionHasNoFirstTry(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		before bool
	}{{"hidden before its first turn", false}, {"hidden after its first tries", true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			p, free := partitionAwaitingItsGraph(t)
			if row.before {
				p.heldTurns(t)
			}
			p.record(t, "private", 1, "preparing")
			if err := p.turn(t, MeaningGraphKinds[0]); err != nil {
				t.Fatalf("the turn of a hidden project's graph = %v, want it passed over", err)
			}
			p.passBesideTheOwedJob(t)
			p.requireNoFirstTries(t)
			free()
			for range 2 {
				if _, err := p.db.BuildMeaningVectorIndexes(t.Context(), GraphBuildBudget{}); err != nil {
					t.Fatal(err)
				}
			}
			p.requireNoFirstTries(t)
		})
	}
}

// TestAProjectDeletedAfterTheListHasNoFirstTry: a pass lists a project's graphs, and the project is
// deleted before their turn, while its partition still stands. The pass builds none of them and
// records no first try.
func TestAProjectDeletedAfterTheListHasNoFirstTry(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := openLabelTestStore(t)
	otherTaskExec(t, db, "insert into projects (key, name, default_assignee) values ('LATE', 'Later', 'alice@example.test')")
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	readyMeaningFill(t, ctx, db)
	built, err := db.runMeaningGraphBuilds(ctx, GraphBuildBudget{}, func(ctx context.Context, conn *pgx.Conn) ([]MeaningGraphBuild, error) {
		builds, err := prepareAwaitedMeaningGraphs(ctx, conn)
		builds = slices.DeleteFunc(builds, func(b MeaningGraphBuild) bool { return b.Partition != "meaning_vectors_p_late" })
		if len(builds) != len(MeaningGraphKinds) {
			t.Errorf("the pass lists %d graphs of LATE, want %d", len(builds), len(MeaningGraphKinds))
		}
		otherTaskExec(t, db, "delete from projects where key = 'LATE'")
		return builds, err
	})
	if err != nil || len(built) != 0 {
		t.Errorf("the pass over a deleted project's graphs built %v and answered %v, want none and no error", built, err)
	}
	if rows := meaningFirstTries(t, db); len(rows) != 0 {
		t.Errorf("the pass left the first tries %q of a deleted project's graphs, want none", rows)
	}
}

func TestTheDropOfAHiddenProjectsPartitionTakesItsFirstTries(t *testing.T) {
	t.Parallel()
	p, free := partitionAwaitingItsGraph(t)
	defer free()
	p.heldTurns(t)
	p.record(t, "private", 1, "preparing")
	if err := p.db.EnsureMeaningVectorPartitions(t.Context()); err != nil {
		t.Fatal(err)
	}
	p.requireNoFirstTries(t)
	p.holdsKey(t, "after the drop and before the next build pass", false)
}

// TestATurnBesideTheDropOfItsPartitionLeavesNoFirstTry: the drop of a hidden project's partition is
// open, with the first tries deleted, when the project is public again. A turn of one of its graphs
// builds nothing and records nothing, before and after the drop commits.
func TestATurnBesideTheDropOfItsPartitionLeavesNoFirstTry(t *testing.T) {
	t.Parallel()
	p, free := partitionAwaitingItsGraph(t)
	p.heldTurns(t)
	free()
	p.record(t, "private", 1, "preparing")
	var drop pgx.Tx
	walk := &meaningVectorWalk{}
	for dropped := false; !dropped; {
		var err error
		if drop, err = p.db.Pool.Begin(t.Context()); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = drop.Rollback(context.WithoutCancel(t.Context())) }()
		if dropped, err = dropMeaningVectorPartitionStep(t.Context(), drop, p.key, 500, walk); err != nil {
			t.Fatal(err)
		}
		if !dropped {
			if err := drop.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
	}
	p.record(t, "public", 2, "cancelled")
	turn := func(when string) {
		t.Helper()
		if err := p.turn(t, MeaningGraphKinds[0]); err != nil {
			t.Fatalf("the turn %s = %v, want the graph passed over", when, err)
		}
		if p.recordFirstTry(t) {
			t.Fatalf("a first try was recorded %s", when)
		}
	}
	turn("beside the open drop")
	if err := drop.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	turn("after the drop")
	p.requireNoFirstTries(t)
	p.holdsKey(t, "after the drop and a turn", false)
}

func TestAFirstTryLeftByAnEarlierReleasesDropHoldsTheKeyUntilTheNextPass(t *testing.T) {
	t.Parallel()
	p, free := partitionAwaitingItsGraph(t)
	defer free()
	p.heldTurns(t)
	p.record(t, "private", 1, "preparing")
	otherTaskExec(t, p.db, "drop table "+p.partition)
	firstTryRow(t, p.db, p.graph(MeaningGraphKinds[0]))
	p.holdsKey(t, "after a drop that leaves the first tries", true)
	p.passBesideTheOwedJob(t)
	p.holdsKey(t, "after the next pass", false)
}

func TestAFirstTryThatGetsNoConnectionDoesNotCallItsProjectBusy(t *testing.T) {
	t.Parallel()
	p, free := partitionAwaitingItsGraph(t)
	free()
	stat := p.db.Pool.Stat()
	for range stat.MaxConns() - stat.AcquiredConns() {
		held, err := p.db.Pool.Acquire(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer held.Release()
	}
	recorded, err := p.db.recordMeaningGraphFirstTry(t.Context(), p.key, p.partition, p.graph(MeaningGraphKinds[0]))
	if recorded || !errors.Is(err, errFirstTryNoConnection) {
		t.Fatalf("the first try beside a full pool = %t, %v, want %v", recorded, err, errFirstTryNoConnection)
	}
}

func TestAFirstTryAsksWhetherItsProjectIsHiddenUnderTheOwnerLock(t *testing.T) {
	t.Parallel()
	t.Run("hidden after the pass read it", func(t *testing.T) {
		t.Parallel()
		p, free := partitionAwaitingItsGraph(t)
		defer free()
		p.record(t, "private", 1, "preparing")
		if p.recordFirstTry(t) {
			t.Fatal("the first try of a hidden project's graph was recorded")
		}
		p.requireNoFirstTries(t)
	})
	t.Run("a switch waits for the row that is being written", func(t *testing.T) {
		t.Parallel()
		p, free := partitionAwaitingItsGraph(t)
		defer free()
		ctx := testwait.Context(t)
		tx, err := p.db.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		if err := LockOwner(ctx, tx, ProjectOwner(p.key)); err != nil {
			t.Fatal(err)
		}
		if recorded, err := recordMeaningGraphFirstTryInTx(ctx, tx, p.key, p.partition, p.graph(MeaningGraphKinds[0])); err != nil || !recorded {
			t.Fatalf("record the first try: %t, %v", recorded, err)
		}
		switched := make(chan error, 1)
		go func() { switched <- p.switchUnderItsLock(ctx, "private", 1, "preparing") }()
		testwait.Until(t, "the switch to wait for the first try", func() (int, bool) {
			return p.waitingFor(t, int(BackendPID(tx)))
		})
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if err := testwait.Receive(t, "the switch to private", switched); err != nil {
			t.Fatal(err)
		}
		if err := p.db.EnsureMeaningVectorPartitions(ctx); err != nil {
			t.Fatal(err)
		}
		p.requireNoFirstTries(t)
	})
	t.Run("a step on another project's partition does not delay the row", func(t *testing.T) {
		t.Parallel()
		p, free := partitionAwaitingItsGraph(t)
		defer free()
		tx, err := p.db.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
		if err := LockOwner(t.Context(), tx, ProjectOwner("OTHER")); err != nil {
			t.Fatal(err)
		}
		if _, err := lockMeaningVectorPartition(t.Context(), tx, "OTHER"); err != nil {
			t.Fatal(err)
		}
		p.heldTurns(t)
	})
}

func TestAFirstTryBesideAnOpenDetachGoesWithTheNextPass(t *testing.T) {
	t.Parallel()
	p, free := partitionAwaitingItsGraph(t)
	defer free()
	p.record(t, "private", 1, "preparing")
	detach, err := p.db.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = detach.Rollback(context.WithoutCancel(t.Context())) }()
	if _, err := dropMeaningVectorPartitionStep(t.Context(), detach, p.key, 500, &meaningVectorWalk{}); err != nil {
		t.Fatal(err)
	}
	p.record(t, "public", 2, "cancelled")
	if !p.recordFirstTry(t) {
		t.Fatal("the first try beside the open detach was not recorded")
	}
	firstTryRow(t, p.db, p.graph(MeaningGraphKinds[0]))
	if err := detach.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	p.passBesideTheOwedJob(t)
	p.requireNoFirstTries(t)
	if p.recordFirstTry(t) {
		t.Fatal("a first try was recorded for a detached partition")
	}
	p.requireNoFirstTries(t)
	p.record(t, "private", 3, "preparing")
	if err := p.db.EnsureMeaningVectorPartitions(t.Context()); err != nil {
		t.Fatal(err)
	}
	p.holdsKey(t, "after the drop", false)
}

// TestAGraphIsNotBuiltBeforeItsFirstTryIsRecorded: a pass builds no graph whose first try it could
// not record, and goes on to the others: to another project's while a write holds the project's owner
// lock, and to the other kinds of one partition where the row of one kind alone is refused. The next
// pass builds what the first left out. A row that fails for another reason than a lock ends its pass.
// A project that becomes hidden while its row waits for that lock gets no row and no graph. Where no
// write holds an owner lock, the test gives each first try a minute, not the program's second, to get
// a connection, so a slow connection on a busy machine ends no pass. The pass of the refused row
// starts while every connection of the shared pool is taken for three seconds. It reaches its first
// try well within two of them, so that try waits longer than the program's second.
func TestAGraphIsNotBuiltBeforeItsFirstTryIsRecorded(t *testing.T) {
	t.Parallel()
	graphsOf := func(partition string) []string {
		names := make([]string, 0, len(MeaningGraphKinds))
		for _, kind := range MeaningGraphKinds {
			names = append(names, MeaningGraphName(partition, kind.Key))
		}
		slices.Sort(names)
		return names
	}
	requireGraphs := func(t *testing.T, pass string, built []string, err error, want []string) {
		t.Helper()
		slices.Sort(built)
		if err != nil || !slices.Equal(built, want) {
			t.Fatalf("%s built %q, %v; want %q", pass, built, err, want)
		}
	}
	requireBuilt := func(t *testing.T, db *Store, pass string, want []string) {
		t.Helper()
		built, err := db.BuildMeaningVectorIndexes(t.Context(), GraphBuildBudget{})
		requireGraphs(t, pass, built, err, want)
	}
	t.Run("a write holds the project", func(t *testing.T) {
		t.Parallel()
		p, free := partitionAwaitingItsGraph(t)
		free()
		tx, err := p.db.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
		if err := LockOwner(t.Context(), tx, ProjectOwner(p.key)); err != nil {
			t.Fatal(err)
		}
		endStatementSnapshot(t, tx)
		requireBuilt(t, p.db, "the pass beside a write of "+p.key, graphsOf("meaning_vectors_p_labl"))
		p.requireNoFirstTries(t)
		if err := tx.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
		requireBuilt(t, p.db, "the pass after the write", graphsOf(p.partition))
	})
	type pass struct {
		built []string
		err   error
	}
	startPass := func(t *testing.T, db *Store) <-chan pass {
		passed := make(chan pass, 1)
		go func() {
			built, err := db.BuildMeaningVectorIndexes(t.Context(), GraphBuildBudget{})
			passed <- pass{built, err}
		}()
		return passed
	}
	t.Run("a write of this process holds the project", func(t *testing.T) {
		t.Parallel()
		p, free := partitionAwaitingItsGraph(t)
		free()
		holder, release := p.holdInTurn(t)
		endStatementSnapshot(t, holder)
		passed := startPass(t, p.db)
		waiting := testwait.Until(t, "the pass to wait for the project in memory, or to end", func() (int, bool) {
			waiting := p.db.Pool.WritersInMemoryForTest()
			return waiting, waiting == 1 || len(passed) > 0
		})
		if waiting != 1 {
			t.Errorf("%d steps wait in memory for the project, want the first try", waiting)
		}
		got := testwait.Receive(t, "the pass beside a write of this process", passed)
		requireGraphs(t, "the pass beside a write of this process", got.built, got.err, graphsOf("meaning_vectors_p_labl"))
		p.requireNoFirstTries(t)
		release()
		requireBuilt(t, p.db, "the pass after the write", graphsOf(p.partition))
	})
	t.Run("the project is hidden while its row waits", func(t *testing.T) {
		t.Parallel()
		p, free := partitionAwaitingItsGraph(t)
		free()
		tx, err := p.db.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
		if err := LockOwner(t.Context(), tx, ProjectOwner(p.key)); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(t.Context(), recordSwitchSQL, p.key, "private", 1, "preparing"); err != nil {
			t.Fatal(err)
		}
		endStatementSnapshot(t, tx)
		passed := startPass(t, p.db)
		testwait.Until(t, "the pass to wait for the project's owner", func() (int, bool) {
			return p.waitingFor(t, int(BackendPID(tx)))
		})
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		got := testwait.Receive(t, "the pass beside the switch", passed)
		requireGraphs(t, "the pass beside the switch", got.built, got.err, graphsOf("meaning_vectors_p_labl"))
		p.requireNoFirstTries(t)
	})
	t.Run("one kind's row is refused", func(t *testing.T) {
		t.Parallel()
		db := openLabelTestStore(t)
		db.meaningGraphFirstTryWait = time.Minute
		if err := db.EnsureMeaningVectorPartitions(t.Context()); err != nil {
			t.Fatal(err)
		}
		readyMeaningFill(t, t.Context(), db)
		all := graphsOf("meaning_vectors_p_labl")
		refused := MeaningGraphName("meaning_vectors_p_labl", MeaningGraphKinds[1].Key)
		otherTaskExec(t, db, `create function refuse_first_try() returns trigger language plpgsql
			as $$ begin raise exception 'the first try is refused' using errcode = 'lock_not_available'; end $$`)
		otherTaskExec(t, db, `create trigger refuse_first_try before insert on index_build_declarations
			for each row when (new.index_name = '`+refused+`') execute function refuse_first_try()`)
		holdEveryConnection(t, db, 3*meaningGraphFirstTryWait)
		built, err := db.runMeaningGraphBuilds(t.Context(), GraphBuildBudget{}, prepareAwaitedMeaningGraphs)
		requireGraphs(t, "the pass whose row of "+refused+" is refused", built, err, slices.DeleteFunc(slices.Clone(all), func(name string) bool { return name == refused }))
		otherTaskExec(t, db, "drop trigger refuse_first_try on index_build_declarations")
		requireBuilt(t, db, "the next pass", []string{refused})
	})
	t.Run("the first kind's row fails for another reason", func(t *testing.T) {
		t.Parallel()
		db := openLabelTestStore(t)
		db.meaningGraphFirstTryWait = time.Minute
		if err := db.EnsureMeaningVectorPartitions(t.Context()); err != nil {
			t.Fatal(err)
		}
		readyMeaningFill(t, t.Context(), db)
		failing := MeaningGraphName("meaning_vectors_p_labl", MeaningGraphKinds[0].Key)
		otherTaskExec(t, db, `create function fail_first_try() returns trigger language plpgsql
			as $$ begin raise exception 'the first try fails'; end $$`)
		otherTaskExec(t, db, `create trigger fail_first_try before insert on index_build_declarations
			for each row when (new.index_name = '`+failing+`') execute function fail_first_try()`)
		for range 2 {
			if built, err := db.BuildMeaningVectorIndexes(t.Context(), GraphBuildBudget{}); len(built) != 0 || err == nil || !strings.Contains(err.Error(), "the first try fails") {
				t.Fatalf("the pass whose row of %s fails built %q, %v; want it to end with that failure and no graph", failing, built, err)
			}
		}
		otherTaskExec(t, db, "drop trigger fail_first_try on index_build_declarations")
		requireBuilt(t, db, "the next pass", graphsOf("meaning_vectors_p_labl"))
	})
}

func endStatementSnapshot(t *testing.T, tx pgx.Tx) {
	t.Helper()
	if _, err := tx.Exec(t.Context(), "select 1", pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatal(err)
	}
}

func holdEveryConnection(t *testing.T, db *Store, hold time.Duration) {
	t.Helper()
	var held []*pgxpool.Conn
	release := sync.OnceFunc(func() {
		for _, conn := range held {
			conn.Release()
		}
	})
	t.Cleanup(release)
	stat := db.Pool.Stat()
	for range stat.MaxConns() - stat.AcquiredConns() {
		conn, err := db.Pool.Acquire(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, conn)
	}
	time.AfterFunc(hold, release)
}

func meaningFirstTries(t *testing.T, db *Store) []string {
	t.Helper()
	rows, err := db.Pool.Query(context.Background(), `select index_name from index_build_declarations
		where version = 0 and starts_with(table_name, 'meaning_vectors') order by index_name`)
	if err != nil {
		t.Fatal(err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return names
}

// TestSettlingKeepsARowForTheQueueOfMeaningGraphs: while graphs wait and none of them has a first
// try, SettleFirstTries writes one row for their queue, which each later call and each pass that ends
// before a turn leave as it is. It goes with a graph's turn, and with the call where no graph waits:
// each is built, or its project is hidden. A graph that is built does not count as one with a first
// try. While the fill is paused or not done, the call and the pass each delete the rows of the queue
// and of the graphs, and write none. A database without meaning vectors has no such row.
func TestSettlingKeepsARowForTheQueueOfMeaningGraphs(t *testing.T) {
	t.Parallel()
	queue := []string{meaningGraphQueueIndex}
	first := MeaningGraphName("meaning_vectors_p_labl", MeaningGraphKinds[0].Key)
	open := func(t *testing.T) *Store {
		t.Helper()
		db := openLabelTestStore(t)
		if err := db.EnsureMeaningVectorPartitions(t.Context()); err != nil {
			t.Fatal(err)
		}
		readyMeaningFill(t, t.Context(), db)
		return db
	}
	read := func(t *testing.T, db *Store) (names []string) {
		t.Helper()
		if err := db.SettleFirstTries(t.Context()); err != nil {
			t.Fatal(err)
		}
		declared, err := db.DeclaredIndexes(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for _, index := range declared {
			if index.Version == 0 && strings.HasPrefix(index.Table, "meaning_vectors") {
				names = append(names, index.Index)
			}
		}
		if rows := meaningFirstTries(t, db); !slices.Equal(rows, names) {
			t.Fatalf("the read answers %q beside the rows %q", names, rows)
		}
		return names
	}
	requireRows := func(t *testing.T, when string, got, want []string) {
		t.Helper()
		if !slices.Equal(got, want) {
			t.Fatalf("%s the rows are %q, want %q", when, got, want)
		}
	}
	t.Run("until a graph has its turn", func(t *testing.T) {
		t.Parallel()
		db := open(t)
		requireRows(t, "at the first read", read(t, db), queue)
		otherTaskExec(t, db, "update index_build_declarations set owed_since = owed_since - interval '7 hours' where version = 0")
		since := firstTryRow(t, db, meaningGraphQueueIndex)
		if since.table != "meaning_vectors" {
			t.Fatalf("the queue's row is on %s, want meaning_vectors", since.table)
		}
		freeCoordinator := holdKey(t, db, meaningVectorsIndexLockKey, false)
		if _, err := db.BuildMeaningVectorIndexes(t.Context(), GraphBuildBudget{}); !errors.Is(err, ErrMeaningVectorIndexBuildHeld) {
			t.Fatalf("the held pass = %v, want ErrMeaningVectorIndexBuildHeld", err)
		}
		requireRows(t, "after a pass with no turn", read(t, db), queue)
		if after := firstTryRow(t, db, meaningGraphQueueIndex); !after.since.Equal(since.since) {
			t.Fatalf("the queue's row moved from %s to %s", since.since, after.since)
		}
		freeCoordinator()
		free := holdKey(t, db, OwedIndexLockKey, false)
		defer free()
		if _, err := db.BuildMeaningVectorIndexes(t.Context(), GraphBuildBudget{}); !errors.Is(err, ErrIndexBuildDeferred) {
			t.Fatalf("the pass beside the owed job's key = %v, want ErrIndexBuildDeferred", err)
		}
		requireRows(t, "after the first turn", meaningFirstTries(t, db), []string{first})
		requireRows(t, "at the read after the first turn", read(t, db), []string{first})
	})
	t.Run("beside a built graph's row", func(t *testing.T) {
		t.Parallel()
		db := open(t)
		if built, err := db.runMeaningGraphBuilds(t.Context(), GraphBuildBudget{},
			awaiting(MeaningGraphBuild{Project: "LABL", Partition: "meaning_vectors_p_labl", Kind: MeaningGraphKinds[0], Index: meaningGraphIndexBuild("meaning_vectors_p_labl", MeaningGraphKinds[0])})); err != nil || len(built) != 1 {
			t.Fatalf("build %s: %v, %v", first, built, err)
		}
		requireRows(t, "once the first graph is built", meaningFirstTries(t, db), []string{first})
		requireRows(t, "at the next read", read(t, db), queue)
		if _, err := db.BuildMeaningVectorIndexes(t.Context(), GraphBuildBudget{}); err != nil {
			t.Fatal(err)
		}
		requireRows(t, "at the read once every graph is built", read(t, db), nil)
	})
	t.Run("not for a hidden project", func(t *testing.T) {
		t.Parallel()
		db := open(t)
		requireRows(t, "while the project is public", read(t, db), queue)
		execFixture(t, t.Context(), db, "hide the project", recordSwitchSQL, "LABL", "private", 1, "preparing")
		requireRows(t, "once the project is hidden", read(t, db), nil)
	})
	for _, off := range []string{"paused = true", "done = false"} {
		t.Run("not while the fill has "+off, func(t *testing.T) {
			t.Parallel()
			db := open(t)
			free := holdKey(t, db, OwedIndexLockKey, false)
			defer free()
			settles := map[string]func(){
				"the read": func() { read(t, db) },
				"the pass": func() {
					if _, err := db.BuildMeaningVectorIndexes(t.Context(), GraphBuildBudget{}); err != nil {
						t.Fatal(err)
					}
				},
			}
			for by, settle := range settles {
				readyMeaningFill(t, t.Context(), db)
				requireRows(t, "before the graph's turn", read(t, db), queue)
				otherTaskExec(t, db, `insert into index_build_declarations (version, schema, table_name, index_name, owed_since)
					values (0, 'public', 'meaning_vectors_p_labl', '`+first+`', now())`)
				otherTaskExec(t, db, "update meaning_vectors_fill set "+off)
				settle()
				requireRows(t, "after "+by, meaningFirstTries(t, db), nil)
			}
		})
	}
	t.Run("not without meaning vectors", func(t *testing.T) {
		t.Parallel()
		db := open(t)
		otherTaskExec(t, db, "drop table meaning_vectors_fill")
		requireRows(t, "without the fill's table", read(t, db), nil)
	})
}
