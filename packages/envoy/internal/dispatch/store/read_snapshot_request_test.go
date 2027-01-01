//go:build testhooks

package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/poolguard"
)

func TestAReadSnapshotOfTheRequestPoolReadsByTheGrantsOfItsOwnSnapshot(t *testing.T) {
	t.Parallel()
	_, request := openRequestProbe(t)
	background := context.Background()
	var resolved, committed atomic.Int64
	checked := WithViewerSource(background, func(context.Context) (*PreparedViewer, error) {
		return Prepare(Viewer{Sees: []string{"PUB", "PRIV"}})
	})
	revoked := WithTransactionViewerSource(checked, func(ctx context.Context, tx pgx.Tx, options pgx.TxOptions) (context.Context, *PreparedViewer, error) {
		if options.IsoLevel != pgx.RepeatableRead || options.AccessMode != pgx.ReadOnly {
			return nil, nil, fmt.Errorf("wrong options: %+v", options)
		}
		prepared, err := Prepare(Viewer{Sees: []string{"PUB"}})
		return context.WithValue(ctx, transactionViewerTestKey{}, resolved.Add(1)), prepared, err
	})
	step := func(context.Context, pgx.Tx) error { committed.Add(1); return nil }
	ctx := poolguard.WithTransactionTracking(WithBeforeRequestWriteCommit(WithBeforeCommit(WithFenceStep(revoked, step), step), step))

	var first, last []int
	snapshot, err := request.ReadSnapshot(ctx, queueProbe(&first))
	if err != nil {
		t.Fatalf("open the snapshot: %v", err)
	}
	defer snapshot.Rollback(ctx)
	if !slices.Equal(first, []int{1}) {
		t.Errorf("the first batch of a snapshot whose reader lost PRIV read %v, want the public row alone", first)
	}
	if carried := TransactionContext(snapshot.Tx()); carried == nil || carried.Value(transactionViewerTestKey{}) != int64(1) {
		t.Errorf("the snapshot's transaction carries %v, want the context its viewer was resolved in", carried)
	}
	if later := readProbe(t, ctx, snapshot); !slices.Equal(later, []int{1}) {
		t.Errorf("a later read of the snapshot read %v, want the public row alone", later)
	}
	if err := snapshot.Commit(ctx, queueProbe(&last)); err != nil {
		t.Fatalf("commit with the last batch: %v", err)
	}
	if !slices.Equal(last, []int{1}) {
		t.Errorf("the last batch read %v, want the public row alone", last)
	}
	if resolved.Load() != 1 || committed.Load() != 0 {
		t.Errorf("the snapshot resolved its viewer %d times and took %d commit steps, want 1 and none", resolved.Load(), committed.Load())
	}
	if poolguard.HoldsPooledConnection(ctx) {
		t.Error("the caller's mark still holds a connection once the snapshot ended")
	}

	var failed []int
	broken := queueProbe(&failed)
	broken.Queue("select 1/0")
	opened, err := request.ReadSnapshot(ctx, broken)
	if opened != nil {
		defer opened.Rollback(ctx)
	}
	if err == nil || poolguard.HoldsPooledConnection(ctx) {
		t.Errorf("a first batch that fails answered %v and the caller holds a connection %t, want its failure and none", err, poolguard.HoldsPooledConnection(ctx))
	}
	for _, refused := range []struct {
		name string
		ctx  context.Context
		want error
	}{{"no viewer", background, ErrNoViewer}, {"no viewer source for a transaction", checked, ErrNoTransactionViewer}} {
		var rows []int
		opened, err := request.ReadSnapshot(refused.ctx, queueProbe(&rows))
		if opened != nil {
			defer opened.Rollback(refused.ctx)
		}
		if !errors.Is(err, refused.want) || rows != nil {
			t.Errorf("a snapshot with %s read %v and answered %v, want no read and %v", refused.name, rows, err, refused.want)
		}
	}
	var every []int
	system, err := request.ReadSnapshot(WithSystemWork(background), queueProbe(&every))
	if err != nil {
		t.Fatalf("open a snapshot for the server's own work: %v", err)
	}
	system.Rollback(background)
	if !slices.Equal(every, []int{1, 2, 3}) {
		t.Errorf("the server's own work read %v in its snapshot, want every row", every)
	}
}
