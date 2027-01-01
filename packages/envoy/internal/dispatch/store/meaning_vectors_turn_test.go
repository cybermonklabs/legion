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

	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func (p partitionedProject) holdInTurn(t *testing.T) (tx pgx.Tx, release func()) {
	t.Helper()
	tx, err := p.db.Pool.BeginInTurn(testwait.Context(t), func(ctx context.Context, tx pgx.Tx) error {
		return LockOwner(ctx, tx, ProjectOwner(p.key))
	})
	if err != nil {
		t.Fatalf("hold the project %s: %v", p.key, err)
	}
	release = sync.OnceFunc(func() { _ = tx.Rollback(context.Background()) })
	testcleanup.Add(t, release)
	return tx, release
}

func (p partitionedProject) attachBehindItsHolder(t *testing.T) (back *meaningVectorReturn, ended <-chan error) {
	t.Helper()
	back, done := &meaningVectorReturn{key: p.key, step: attachMeaningVectors}, make(chan error, 1)
	go func() {
		_, err := back.run(testwait.Context(t), p.db, meaningVectorMoveBatch, time.Now().Add(time.Hour))
		done <- err
	}()
	testwait.Until(t, "the attach to wait for its project in memory", func() (int, bool) {
		select {
		case err := <-done:
			t.Fatalf("the attach ended while its project was busy: %v", err)
		default:
		}
		waiting := p.db.Pool.WritersInMemoryForTest()
		return waiting, waiting == 1
	})
	return back, done
}

func TestAnAttachWaitsForItsBusyProjectWithNoConnection(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	p := seedPartitionedProject(t, db, "MVTURN", 3)
	_, release := p.holdInTurn(t)
	_, ended := p.attachBehindItsHolder(t)
	if held := db.Pool.Stat().AcquiredConns(); held != 1 {
		t.Errorf("beside the holder of the project %d connections are in use, want the holder's alone", held)
	}
	release()
	if err := testwait.Receive(t, "the attach once its project is free", ended); err != nil {
		t.Fatal(err)
	}
	p.requireVectors(t, "after the attach", p.partition, "", "")
}

type tableLockSight struct {
	t    *testing.T
	mu   sync.Mutex
	asks []string
}

func (s *tableLockSight) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !strings.Contains(data.SQL, "in share update exclusive mode") {
		return ctx
	}
	read, err := conn.PgConn().Exec(ctx, `select pg_catalog.current_setting('lock_timeout') || case when exists (
		select from pg_catalog.pg_locks where pid = pg_catalog.pg_backend_pid() and locktype = 'advisory') then ' with the project' else '' end`).ReadAll()
	if err != nil {
		s.t.Errorf("read how long the attach waits for the tables: %v", err)
		return ctx
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asks = append(s.asks, string(read[0].Rows[0][0]))
	return ctx
}

func (*tableLockSight) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestATableLockThatStartsWhileTheAttachWaitsHoldsUpNoWriterOfTheProject(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, key, lock string
		asks            []string
	}{
		{"a vacuum", "MVLOCKED", `lock table public.meaning_vectors_default in share update exclusive mode`, []string{"5s", "500ms with the project"}},
		{"a change of the projects table", "MVTABLE", `lock table public.projects in access exclusive mode`, []string{"5s"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			db, sight := openLabelTestStore(t), &tableLockSight{t: t}
			ctx := testwait.Context(t)
			p := seedPartitionedProject(t, db, test.key, 3)
			p.db = &Store{Pool: newTracedTurnProcess(t, db, "attach-tables", db.Pool.TurnLimits(), sight).pool}
			_, release := p.holdInTurn(t)
			_, ended := p.attachBehindItsHolder(t)
			locker, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = locker.Rollback(context.WithoutCancel(ctx)) }()
			readerSQL(t, locker, test.lock)
			release()
			testwait.Until(t, "the attach to wait for the table, or to end", func() (int, bool) {
				waiting, waits := p.waitingFor(t, int(BackendPID(locker)))
				return waiting, waits || len(ended) > 0
			})
			_, freed := p.holdInTurn(t)
			freed()
			if err := testwait.Receive(t, "the attach beside the table's lock", ended); !errors.Is(err, errMeaningVectorPartitionsBusy) {
				t.Errorf("the attach beside the table's lock ended with %v, want %v", err, errMeaningVectorPartitionsBusy)
			}
			if asks := sight.asks; !slices.Equal(asks, test.asks) {
				t.Errorf("the attach waits for its tables for %q, want %q", asks, test.asks)
			}
			if err := locker.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			p.runPass(t, meaningVectorMoveBatch)
			p.requireVectors(t, "after the lock and the next pass", p.partition, "", "")
		})
	}
}

func TestAnAttachBehindAnotherProcessNeedsAPlaceToStandInLine(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	limits := db.Pool.TurnLimits()
	issues := turnIssues(limits.Places)
	p := seedPartitionedProject(t, db, "MVPLACE", 1)
	process := newTurnProcess(t, db, "attach-places", limits)
	p.db = &Store{Pool: process.pool}
	release := holdOutside(t, db, append(slices.Clone(issues), ProjectOwner(p.key))...)
	var writers []<-chan turnWriteResult
	for _, issue := range issues {
		writers = append(writers, process.start(turnRequestContext(t), "a write to "+issue.Key, lockEach(issue)))
	}
	process.awaitCounts("each place taken", turnCounts{inLine: limits.Places})
	_, ended := p.attachBehindItsHolder(t)
	inLine := testwait.Until(t, "the attach to stand in PostgreSQL's line, or to end", func() (int, bool) {
		inLine := process.counts().inLine
		return inLine, inLine > limits.Places || len(ended) > 0
	})
	if inLine > limits.Places {
		t.Errorf("%d turns stand in PostgreSQL's line, want no more than the %d places", inLine, limits.Places)
		release()
	}
	if err := testwait.Receive(t, "the attach that found no place", ended); inLine == limits.Places && !errors.Is(err, errMeaningVectorProjectBusy) {
		t.Errorf("the attach that found no place ended with %v, want %v", err, errMeaningVectorProjectBusy)
	}
	release()
	commitEach(t, process, writers)
	process.requireNobodyLeft()
}

func TestAPassOverTheProjectsLetsTheWritesGoFirstForOneTime(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	first, second := seedPartitionedProject(t, db, "MVFIRST", 1), seedPartitionedProject(t, db, "MVSECOND", 1)
	_, releaseFirst := first.holdInTurn(t)
	_, releaseSecond := second.holdInTurn(t)
	passed := make(chan error, 1)
	go func() { passed <- first.pass(1).run(testwait.Context(t)) }()
	awaitStep := func(p partitionedProject, what string, is func(givingWay, placed int) bool) (givingWay int) {
		testwait.Until(t, what, func() (placed int, stands bool) {
			givingWay, placed = db.Pool.StepsWaitingForOwnerForTest(ProjectOwner(p.key))
			return placed, is(givingWay, placed) || len(passed) > 0
		})
		return givingWay
	}
	awaitStep(first, "the attach of the first project to take its place", func(_, placed int) bool { return placed == 1 })
	releaseFirst()
	if awaitStep(second, "the attach of the second project to wait", func(givingWay, placed int) bool { return givingWay+placed == 1 }) != 0 {
		t.Error("the pass lets the writes of the second project go first after it did so for those of the first, want one time for the whole pass")
	}
	releaseSecond()
	if err := testwait.Receive(t, "the pass once both projects are free", passed); err != nil {
		t.Fatal(err)
	}
	if !first.attached(t) || !second.attached(t) {
		t.Errorf("after the pass the first project is attached = %t and the second = %t, want both", first.attached(t), second.attached(t))
	}
}

func TestAPassGoesOnPastAProjectThatStaysBusy(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	busy, gone, later := seedPartitionedProject(t, db, "MVABUSY", 1), seedPartitionedProject(t, db, "MVGONE", 1), seedPartitionedProject(t, db, "MVLATER", 3)
	if _, err := (&meaningVectorReturn{key: gone.key, step: attachMeaningVectors}).run(t.Context(), db, meaningVectorMoveBatch, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	_, release := busy.holdInTurn(t)
	passed := make(chan error, 1)
	go func() { passed <- busy.pass(1).run(testwait.Context(t)) }()
	testwait.Eventually(t, "the pass to wait for the busy project in memory", func() bool { return db.Pool.WritersInMemoryForTest() == 1 })
	gone.record(t, "private", 1, "committed")
	if err := testwait.Receive(t, "the pass to go on past the busy project", passed); err != nil {
		t.Fatal(err)
	}
	gone.holdsKey(t, "after the pass during which the project became private", false)
	if busy.attached(t) || !later.attached(t) {
		t.Errorf("after the pass the busy project is attached = %t and the one behind it = %t, want false and true", busy.attached(t), later.attached(t))
	}
	release()
	busy.runPass(t, 1)
	busy.requireVectors(t, "after the next pass", busy.partition, "", "")
}

func TestAProjectMadePrivateWhileItsAttachWaitsGetsNoName(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	p := seedPartitionedProject(t, db, "MVHIDES", 3)
	holder, _ := p.holdInTurn(t)
	back, ended := p.attachBehindItsHolder(t)
	if _, err := holder.Exec(ctx, recordSwitchSQL, p.key, "private", 1, "committed"); err != nil {
		t.Fatal(err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the attach of the project that became private", ended); err != nil {
		t.Fatal(err)
	}
	if back.step != listMeaningVectorsAgain {
		t.Errorf("the attach of the project that became private goes on with step %d, want it to list the projects again", back.step)
	}
	p.holdsKey(t, "after the attach that waited", false)
}
