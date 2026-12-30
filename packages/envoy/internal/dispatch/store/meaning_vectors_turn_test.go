//go:build testhooks

package store

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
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

func TestAVacuumThatStartsWhileTheAttachWaitsHoldsUpNoWriterOfTheProject(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	p := seedPartitionedProject(t, db, "MVLOCKED", 3)
	_, release := p.holdInTurn(t)
	_, ended := p.attachBehindItsHolder(t)
	vacuum, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = vacuum.Rollback(context.WithoutCancel(ctx)) }()
	readerSQL(t, vacuum, `lock table public.meaning_vectors_default in share update exclusive mode`)
	release()
	testwait.Until(t, "the attach to wait for the vacuum, or to end", func() (int, bool) {
		waiting, waits := p.waitingFor(t, int(vacuum.Conn().PgConn().PID()))
		return waiting, waits || len(ended) > 0
	})
	asked := time.Now()
	_, freed := p.holdInTurn(t)
	if waited := time.Since(asked); waited > meaningVectorMoveSlice/2 {
		t.Errorf("a writer of the project waited %s for the attach that waits for a vacuum, want at most the 500 ms that the attach has for a table", waited)
	}
	freed()
	if err := testwait.Receive(t, "the attach beside the vacuum", ended); !errors.Is(err, errMeaningVectorPartitionsBusy) {
		t.Errorf("the attach beside the vacuum ended with %v, want %v", err, errMeaningVectorPartitionsBusy)
	}
	if err := vacuum.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	p.runPass(t, meaningVectorMoveBatch)
	p.requireVectors(t, "after the vacuum and the next pass", p.partition, "", "")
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
