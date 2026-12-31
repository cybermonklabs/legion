//go:build testhooks

package processes

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type instanceHooks struct {
	AfterFenceRow  func()
	AfterBeatBegin func(uint32)
}

func (h instanceHooks) afterFenceRowWritten() {
	if h.AfterFenceRow != nil {
		h.AfterFenceRow()
	}
}

func (h instanceHooks) afterBeatBegun(tx pgx.Tx) {
	if h.AfterBeatBegin != nil {
		h.AfterBeatBegin(tx.Conn().PgConn().PID())
	}
}

func Prune(ctx context.Context, db store.Queryer) (int64, error) {
	return prune(ctx, db)
}
