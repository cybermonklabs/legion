//go:build !testhooks

package docs

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock"
)

// roomSettleDue is empty: the production build keeps no settlement's due time, which only the
// testhooks build's IdleForTest reads. The testhooks build's twin holds it.
type roomSettleDue struct{}

func (*roomSettleDue) arm(clock.Clock, time.Duration) {}

// settleSeams is empty: the production build sets no hook in a settlement. The testhooks build's
// twin holds the three a test sets (AfterSettleLockForTest, BeforeSettleStartForTest,
// AfterSettleVersionWriteForTest).
type settleSeams struct{}

func (*settleSeams) afterLock(string) {}

func (*settleSeams) beforeStart(string) {}

func (*settleSeams) afterVersionWrite(string) error { return nil }

// nameSettlement does nothing and answers nil: the production build sends no statement to name a
// settlement's transaction.
func (*testHooks) nameSettlement(context.Context, pgx.Tx) error { return nil }

// countDocumentRender does nothing: the production build records no rendering. The testhooks
// build's twin records each on the record a test installed.
func countDocumentRender(string) {}

// countBlockReadBack does nothing: the production build counts no read-back of a block. The
// testhooks build's twin counts each on the count a test installed.
func countBlockReadBack() {}

// latePublicationStamped is false: production publishes at the late pass's own event.
func latePublicationStamped(context.Context) bool { return false }
