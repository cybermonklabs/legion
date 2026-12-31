//go:build testhooks

package store

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

func (p partitionedProject) heldPass(t *testing.T) {
	t.Helper()
	if _, err := p.db.BuildMeaningVectorIndexes(t.Context(), GraphBuildBudget{}); !errors.Is(err, ErrMeaningVectorIndexBuildHeld) {
		t.Fatalf("the held pass = %v, want ErrMeaningVectorIndexBuildHeld", err)
	}
}

func partitionAwaitingItsGraph(t *testing.T) (p partitionedProject, free func()) {
	t.Helper()
	db := openLabelTestStore(t)
	p = seedPartitionedProject(t, db, "SECR", 2)
	if err := db.EnsureMeaningVectorPartitions(t.Context()); err != nil {
		t.Fatal(err)
	}
	otherTaskExec(t, db, "update meaning_vectors_fill set done = true, paused = false, requires_backup = false")
	return p, holdKey(t, db, meaningVectorsIndexLockKey, false)
}

func TestAHiddenProjectsPartitionHasNoFirstTry(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		before bool
	}{{"hidden before the first pass", false}, {"hidden after a first try", true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			p, free := partitionAwaitingItsGraph(t)
			if row.before {
				p.heldPass(t)
				firstTryRow(t, p.db, p.partition+"_hnsw")
			}
			p.record(t, "private", 1, "preparing")
			p.heldPass(t)
			requireNoFirstTry(t, p.db, p.partition+"_hnsw")
			free()
			for range 2 {
				if _, err := p.db.BuildMeaningVectorIndexes(t.Context(), GraphBuildBudget{}); err != nil {
					t.Fatal(err)
				}
			}
			requireNoFirstTry(t, p.db, p.partition+"_hnsw")
		})
	}
}

func TestTheDropOfAHiddenProjectsPartitionTakesItsFirstTry(t *testing.T) {
	t.Parallel()
	p, free := partitionAwaitingItsGraph(t)
	defer free()
	p.heldPass(t)
	firstTryRow(t, p.db, p.partition+"_hnsw")
	p.record(t, "private", 1, "preparing")
	if err := p.db.EnsureMeaningVectorPartitions(t.Context()); err != nil {
		t.Fatal(err)
	}
	requireNoFirstTry(t, p.db, p.partition+"_hnsw")
	p.holdsKey(t, "after the drop and before the next build pass", false)
}

func TestAFirstTryLeftByAnEarlierReleasesDropHoldsTheKeyUntilTheNextPass(t *testing.T) {
	t.Parallel()
	p, free := partitionAwaitingItsGraph(t)
	defer free()
	p.heldPass(t)
	p.record(t, "private", 1, "preparing")
	otherTaskExec(t, p.db, "drop table "+p.partition)
	firstTryRow(t, p.db, p.partition+"_hnsw")
	p.holdsKey(t, "after a drop that leaves the first try", true)
	p.heldPass(t)
	p.holdsKey(t, "after the next pass", false)
}

func TestAFirstTryAsksWhetherItsProjectIsHiddenUnderTheOwnerLock(t *testing.T) {
	t.Parallel()
	t.Run("hidden after the pass listed it", func(t *testing.T) {
		t.Parallel()
		p, free := partitionAwaitingItsGraph(t)
		defer free()
		p.record(t, "private", 1, "preparing")
		if err := p.db.recordMeaningVectorFirstTry(t.Context(), p.key); err != nil {
			t.Fatal(err)
		}
		requireNoFirstTry(t, p.db, p.partition+"_hnsw")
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
		if err := recordMeaningVectorFirstTryStep(ctx, tx, p.key); err != nil {
			t.Fatal(err)
		}
		switched := make(chan error, 1)
		go func() { switched <- p.switchUnderItsLock(ctx, "private", 1, "preparing") }()
		testwait.Until(t, "the switch to wait for the first try", func() (int, bool) {
			return p.waitingFor(t, int(tx.Conn().PgConn().PID()))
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
		requireNoFirstTry(t, p.db, p.partition+"_hnsw")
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
		if _, err := lockMeaningVectorPartition(t.Context(), tx, "OTHER", ProjectOwner("OTHER")); err != nil {
			t.Fatal(err)
		}
		p.heldPass(t)
		firstTryRow(t, p.db, p.partition+"_hnsw")
	})
}

func TestAFirstTryBesideAnOpenDetachGoesWithTheNextPass(t *testing.T) {
	t.Parallel()
	p, free := partitionAwaitingItsGraph(t)
	defer free()
	graph := p.partition + "_hnsw"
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
	if err := p.db.recordMeaningVectorFirstTry(t.Context(), p.key); err != nil {
		t.Fatal(err)
	}
	firstTryRow(t, p.db, graph)
	if err := detach.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	p.heldPass(t)
	requireNoFirstTry(t, p.db, graph)
	if err := p.db.recordMeaningVectorFirstTry(t.Context(), p.key); err != nil {
		t.Fatal(err)
	}
	requireNoFirstTry(t, p.db, graph)
	p.record(t, "private", 3, "preparing")
	if err := p.db.EnsureMeaningVectorPartitions(t.Context()); err != nil {
		t.Fatal(err)
	}
	p.holdsKey(t, "after the drop", false)
}

func TestAGraphIsNotBuiltBeforeItsFirstTryIsRecorded(t *testing.T) {
	t.Parallel()
	p, free := partitionAwaitingItsGraph(t)
	free()
	graph := p.partition + "_hnsw"
	tx, err := p.db.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
	if err := LockOwner(t.Context(), tx, ProjectOwner(p.key)); err != nil {
		t.Fatal(err)
	}
	endStatementSnapshot(t, tx)
	built, err := p.db.BuildMeaningVectorIndexes(t.Context(), GraphBuildBudget{})
	if want := []string{"meaning_vectors_p_labl_hnsw"}; err != nil || !slices.Equal(built, want) {
		t.Fatalf("a pass beside a write of %s built %q, %v; want %q, and %s left to the next pass", p.key, built, err, want, graph)
	}
	requireNoFirstTry(t, p.db, graph)
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	built, err = p.db.BuildMeaningVectorIndexes(t.Context(), GraphBuildBudget{})
	if want := []string{graph}; err != nil || !slices.Equal(built, want) {
		t.Fatalf("the pass after the write built %q, %v; want %q", built, err, want)
	}
}

func endStatementSnapshot(t *testing.T, tx pgx.Tx) {
	t.Helper()
	if _, err := tx.Exec(t.Context(), "select 1", pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatal(err)
	}
}
