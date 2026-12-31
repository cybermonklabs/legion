//go:build !testhooks

package docs

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
)

type roomSettleDue struct{}

func (*roomSettleDue) arm(clock.Clock, time.Duration) {}

type settleSeams struct{}

func (*settleSeams) afterLock(string) {}

func (*settleSeams) beforeStart(string) {}

func (*settleSeams) afterVersionWrite(string) error { return nil }

type blockIndexSeams struct{}

func (*blockIndexSeams) afterWrite(string, int, bool) error { return nil }

func (*blockIndexSeams) afterBatch(string, bool) error { return nil }

type issueSeams struct{}

func (*issueSeams) beforeWake(string) {}

func (*issueSeams) afterMissingRecord(string) {}

func (*issueSeams) beforeSocketRecord(string) {}

func (*testHooks) nameSettlement(context.Context, pgx.Tx) error { return nil }

func countDocumentRender(string) {}

func countStoredDecode(int) {}

func countBlockReadBack() {}

func (*Service) pauseBeforeToken(context.Context, string) {}

func (*Service) pauseAfterTokenRead(context.Context, string) {}
