//go:build testhooks

package verification

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// PassForTest runs one pass of the writer under lease, as Run does on a wake: a catch-up, then
// rounds until no due mark is left. It answers when the earliest kept mark falls due, or the zero
// time.
func (w *Writer) PassForTest(ctx context.Context, lease *pgxpool.Conn) time.Time {
	return w.pass(ctx, lease)
}
