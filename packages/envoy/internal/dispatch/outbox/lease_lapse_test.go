package outbox

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/clock/clocktest"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// errLostAnswer is the take's commit landing with its answer lost; errFailedLapse is the first
// cleanup lapse failing. Together they make duty.TryHold return ErrTakeUnsettled with a committed
// row that no hold renews -- the one state a stopped holder must settle.
var (
	errLostAnswer  = errors.New("the take's commit answer never reached this process")
	errFailedLapse = errors.New("the first cleanup lapse failed")
)

type txBeginner interface {
	BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error)
}

// unsettledHolds is the take-seam pool for the per-caller control: the hold's claim commits but its
// answer is reported lost (losingCommitTx), and the first LapseHeldBy fails, so the take leaves a
// committed row that only a retry of the lapse frees. duty.TryHold takes its hold in a transaction
// (it casts the pool to a BeginTx-capable one), so the lost answer is reported from Commit and the
// failed lapse from Exec.
type unsettledHolds struct {
	duty.Holds
	beginner txBeginner
	failed   atomic.Bool
}

func newUnsettledHolds(pool interface {
	duty.Holds
	txBeginner
}) *unsettledHolds {
	return &unsettledHolds{Holds: pool, beginner: pool}
}

func (u *unsettledHolds) BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error) {
	tx, err := u.beginner.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return &losingCommitTx{Tx: tx}, nil
}

func (u *unsettledHolds) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if strings.HasPrefix(sql, "with lapsed as") && u.failed.CompareAndSwap(false, true) {
		return pgconn.CommandTag{}, errFailedLapse
	}
	return u.Holds.Exec(ctx, sql, args...)
}

type losingCommitTx struct {
	pgx.Tx
}

func (t *losingCommitTx) Commit(ctx context.Context) error {
	if err := t.Tx.Commit(context.WithoutCancel(ctx)); err != nil {
		return err
	}
	return errLostAnswer
}

// When the outbox's take of the publisher hold loses its commit answer and its first cleanup lapse
// fails, the row is committed but no hold here renews or frees it (duty.ErrTakeUnsettled). Run's
// stop must retry that lapse, so the committed row is free rather than kept for the hold's whole TTL.
//
// The per-caller control for the outbox arm of the shared duty.UnsettledTake fix, through the inert
// takePool seam. The dial blocks, so no connection event wakes the standby, and its clock is a fake
// nothing advances, so its holdRetry timer never fires: between the failed take and the stop nothing
// retries the lapse but the stop. On the pre-fix caller (950e7299^, which neither records nor
// settles an unsettled take), the run stops without retrying and the committed row stays live: this
// fails.
func TestAnOutboxStoppingAfterAFailedLapseRetriesIt(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	o := New(Deps{
		Store:     database,
		Publisher: &recordingPublisher{},
		Broker:    events.NewBroker(),
		Listen:    func(ctx context.Context) (*pgx.Conn, error) { <-ctx.Done(); return nil, ctx.Err() },
	})
	leases := newUnsettledHolds(database.Pool)
	o.takePool = leases
	o.clock = clocktest.New(time.Time{})
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() { defer close(stopped); o.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the outbox run to stop", stopped)
	})
	// failed is atomic, so the stop's return from standby, which runs after tryHold has recorded
	// the unsettled take, sees it pending.
	waitFor(t, "the outbox's first cleanup lapse to fail", func() bool { return leases.failed.Load() })
	cancel()
	testwait.Receive(t, "the outbox run to stop", stopped)
	if _, left, err := duty.HoldToken(context.Background(), database.Pool, publisherHold); err != nil || left > 0 {
		t.Fatalf("after the stopped outbox's run returned, %s has %v left (err %v); want it free: its stop did not retry the failed lapse",
			publisherHold, left, err)
	}
}
