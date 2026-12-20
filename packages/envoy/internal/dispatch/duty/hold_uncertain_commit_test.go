package duty_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var errLostCommitAnswer = errors.New("the committed take's answer was lost")
var errLapseFailed = errors.New("the lapse failed")

type lostCommitPool struct {
	duty.Holds
	pool      *store.Pool
	failLapse bool
}

func (p *lostCommitPool) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if p.failLapse && strings.HasPrefix(sql, "with lapsed as") {
		return pgconn.CommandTag{}, errLapseFailed
	}
	return p.Holds.Exec(ctx, sql, args...)
}

func (p *lostCommitPool) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return lostCommitTx{Tx: tx}, nil
}
func (p *lostCommitPool) BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error) {
	tx, err := p.pool.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return lostCommitTx{Tx: tx}, nil
}

type lostCommitTx struct{ pgx.Tx }

func (tx lostCommitTx) Commit(ctx context.Context) error {
	if err := tx.Tx.Commit(ctx); err != nil {
		return err
	}
	return errLostCommitAnswer
}

// All TryHold callers need an uncertain commit's row freed, not only delivery's stop. The wrapper
// commits for real then loses the answer; the take must lapse its row before returning the error.
func TestATakeWhoseCommitAnswerIsLostLapsesItsOwnRow(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	pool := &lostCommitPool{Holds: database.Pool, pool: database.Pool}
	hold, err := duty.TryHold(context.Background(), pool, holdName, uuid.New(), duty.HoldOptions{TTL: time.Hour, Renew: time.Second, Margin: time.Second})
	if hold != nil || !errors.Is(err, errLostCommitAnswer) || errors.Is(err, duty.ErrTakeUnsettled) {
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
	pool := &lostCommitPool{Holds: database.Pool, pool: database.Pool, failLapse: true}
	hold, err := duty.TryHold(context.Background(), pool, holdName, uuid.New(), duty.HoldOptions{TTL: time.Hour, Renew: time.Second, Margin: time.Second})
	if hold != nil || !errors.Is(err, errLostCommitAnswer) || !errors.Is(err, duty.ErrTakeUnsettled) || !errors.Is(err, errLapseFailed) {
		t.Fatalf("take with failed cleanup = %v, %v; want the commit and cleanup errors", hold, err)
	}
	left, _, readErr := duty.Expiry(context.Background(), database.Pool, holdName)
	if readErr != nil || left <= 0 {
		t.Fatalf("control: the refused cleanup left %s on the hold: %v; want a live row", left, readErr)
	}
}
