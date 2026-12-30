package cievents

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type interleavedPool struct {
	pool    *store.Pool
	between func()
	once    sync.Once
}

func (p *interleavedPool) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return p.pool.Query(ctx, sql, args...)
}

func (p *interleavedPool) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return interleavedRow{row: p.pool.QueryRow(ctx, sql, args...), pool: p}
}

func (p *interleavedPool) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	tx, err := p.pool.BeginTx(ctx, options)
	if err != nil {
		return nil, err
	}
	return interleavedTx{Tx: tx, pool: p}, nil
}

type interleavedTx struct {
	pgx.Tx
	pool *interleavedPool
}

func (tx interleavedTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return interleavedRow{row: tx.Tx.QueryRow(ctx, sql, args...), pool: tx.pool}
}

type interleavedRow struct {
	row  pgx.Row
	pool *interleavedPool
}

func (r interleavedRow) Scan(dest ...any) error {
	err := r.row.Scan(dest...)
	r.pool.once.Do(r.pool.between)
	return err
}

// A read of a head through a pool reads the lane's state and the head's facts at one moment. Here
// a backfill's hold of the head and the CI intake's apply of the answer it protects, a status made
// after the activation, commit between the read's first statement, which reads the lane's state,
// and the statements that read the head's facts. The read answers the head as it stood before both
// (no row of it), never the status without its hold, which would read whole. After the read, the
// head reads known and held.
//
// Mutant (fails): each statement of a pool-backed read on its own snapshot (the head reads known
// and whole with its status and no hold).
func TestAPoolBackedReadSeesTheLaneAndTheFactsAtOneMoment(t *testing.T) {
	pool, _ := testPool(t)
	sha := headSHA(85)
	interleaved := &interleavedPool{pool: pool, between: func() {
		if err := HoldHead(t.Context(), pool, HeadHold{Activation: 1, Repo: testRepo, SHA: sha, Kind: contracts.GithubStatusKind,
			Cause: "backfill:reading:" + testRepo + ":" + sha + ":1", StreamEpoch: testEpoch, StreamSeq: 1}); err != nil {
			t.Errorf("hold the head between the read's statements: %v", err)
		}
		statusAt(t, pool, sha, "ci/x", 850, time.Now(), 2)
	}}
	head, err := StoreReader{Queryer: interleaved}.Read(t.Context(), testRepo, sha)
	if err != nil {
		t.Fatal(err)
	}
	if head.Known && head.Whole() {
		t.Errorf("a read the hold and the status committed between reads known and whole with %+v, want the head as it stood before both",
			head.Statuses)
	}
	after := laneHead(t, pool, sha)
	if !after.Known || !slices.Contains(after.Missing, Gap{Reason: GapHeadBeforeActivation, FromStatus: true}) {
		t.Errorf("after the read the head is known %t with gaps %+v, want known and held by its statuses", after.Known, after.Missing)
	}
}
