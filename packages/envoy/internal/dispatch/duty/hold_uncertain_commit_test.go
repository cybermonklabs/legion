package duty_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/duty/dutytest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// All TryHold callers need an uncertain commit's row freed, not only delivery's stop. The wrapper
// commits for real then loses the answer; the take must lapse its row before returning the error.
func TestATakeWhoseCommitAnswerIsLostLapsesItsOwnRow(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	pool := &dutytest.LostAnswers{Takes: database.Pool}
	hold, err := duty.TryHold(context.Background(), pool, holdName, uuid.New(), duty.HoldOptions{TTL: time.Hour, Renew: time.Second, Margin: time.Second, TakeIdle: takeIdleTestOff})
	if hold != nil || !errors.Is(err, dutytest.ErrLostAnswer) || errors.Is(err, duty.ErrTakeUnsettled) {
		t.Fatalf("take whose commit answer is lost = %v, %v; want the commit error, a settled row and no hold", hold, err)
	}
	left, _, readErr := duty.Expiry(context.Background(), database.Pool, holdName)
	if readErr != nil || left > 0 {
		t.Fatalf("after the unanswered take returned, the row has %s left: %v; want it free", left, readErr)
	}
}

// If the database refuses the cleanup, TryHold returns both the uncertain commit and the lapse
// error rather than reporting that the potentially live row was freed.
func TestATakeWhoseUnansweredCommitCannotBeLapsedReportsBothErrors(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	pool := &dutytest.LostAnswers{Takes: database.Pool, FailFirstLapse: true}
	hold, err := duty.TryHold(context.Background(), pool, holdName, uuid.New(), duty.HoldOptions{TTL: time.Hour, Renew: time.Second, Margin: time.Second, TakeIdle: takeIdleTestOff})
	if hold != nil || !errors.Is(err, dutytest.ErrLostAnswer) || !errors.Is(err, duty.ErrTakeUnsettled) || !errors.Is(err, dutytest.ErrFailedLapse) {
		t.Fatalf("take with failed cleanup = %v, %v; want the commit and cleanup errors", hold, err)
	}
	left, _, readErr := duty.Expiry(context.Background(), database.Pool, holdName)
	if readErr != nil || left <= 0 {
		t.Fatalf("control: the refused cleanup left %s on the hold: %v; want a live row", left, readErr)
	}
}

// cancelOnCommitPool is the production way a commit's answer is lost: the caller's context ends
// while COMMIT is in flight. The server commits, but the client reads a cancellation, so the row
// lands with no answer. The take's cleanup must still free it, which it can only do because it
// lapses on a context detached from the caller's (context.WithoutCancel). With the detach removed,
// the lapse is cancelled too and the row stays live: this row fails then.
type cancelOnCommitPool struct {
	duty.Takes
	cancel context.CancelFunc
}

func (p *cancelOnCommitPool) BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error) {
	tx, err := p.Takes.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return &cancelOnCommitTx{Tx: tx, owner: p}, nil
}

type cancelOnCommitTx struct {
	pgx.Tx
	owner *cancelOnCommitPool
}

func (tx *cancelOnCommitTx) Commit(ctx context.Context) error {
	if err := tx.Tx.Commit(context.WithoutCancel(ctx)); err != nil {
		return err
	}
	tx.owner.cancel()
	return context.Canceled
}

// A take whose caller's context ends during COMMIT still frees its committed row, because its
// cleanup lapse runs on a context detached from the caller's. The returned error does not wrap
// ErrTakeUnsettled, since the lapse succeeded.
func TestATakeWhoseContextEndsDuringCommitLapsesItsOwnRow(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pool := &cancelOnCommitPool{Takes: database.Pool, cancel: cancel}
	hold, err := duty.TryHold(ctx, pool, holdName, uuid.New(), duty.HoldOptions{TTL: time.Hour, Renew: time.Second, Margin: time.Second, TakeIdle: takeIdleTestOff})
	if hold != nil || !errors.Is(err, context.Canceled) || errors.Is(err, duty.ErrTakeUnsettled) {
		t.Fatalf("take whose context ended during commit = %v, %v; want the cancellation, a settled row and no hold", hold, err)
	}
	left, _, readErr := duty.Expiry(context.Background(), database.Pool, holdName)
	if readErr != nil || left > 0 {
		t.Fatalf("after the cancelled-commit take returned, the row has %s left: %v; want it free", left, readErr)
	}
}
