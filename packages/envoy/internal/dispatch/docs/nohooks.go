//go:build !testhooks

package docs

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// settleSeams is empty: the production build sets no hook in a settlement. The testhooks build's
// twin holds the three a test sets (AfterSettleLockForTest, BeforeSettleStartForTest,
// AfterSettleVersionWriteForTest).
type settleSeams struct{}

// afterLock does nothing.
func (*settleSeams) afterLock(string) {}

// beforeStart does nothing.
func (*settleSeams) beforeStart(string) {}

// afterVersionWrite does nothing and answers nil.
func (*settleSeams) afterVersionWrite(string) error { return nil }

// nameSettlement does nothing and answers nil: the production build sends no statement to name a
// settlement's transaction.
func (*testHooks) nameSettlement(context.Context, pgx.Tx) error { return nil }

// countDocumentRender does nothing: the production build records no rendering. The testhooks
// build's twin records each on the record a test installed.
func countDocumentRender(string) {}
