package duty_test

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type nonTransactionalHoldPool struct {
	duty.Holds
	takeSent atomic.Bool
}

func (p *nonTransactionalHoldPool) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if strings.HasPrefix(sql, "insert into duty_holds") {
		p.takeSent.Store(true)
	}
	return p.Holds.Exec(ctx, sql, args...)
}

// A take cannot safely use a pool that sends only one statement: a cancelled send could still
// arrive after its caller stopped. Refuse such a pool before sending any take.
func TestATakeRefusesAPoolThatCannotOpenATransaction(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	pool := &nonTransactionalHoldPool{Holds: database.Pool}
	hold, err := duty.TryHold(context.Background(), pool, holdName, uuid.New(), duty.HoldOptions{TTL: time.Hour, Renew: time.Second, Margin: time.Second})
	if hold != nil {
		t.Cleanup(func() { _ = hold.Release(context.Background()) })
	}
	if hold != nil || err == nil || !strings.Contains(err.Error(), "transaction") || pool.takeSent.Load() {
		t.Fatalf("take with a nontransactional pool = %v, %v; sent=%t; want an error before any take", hold, err, pool.takeSent.Load())
	}
}
