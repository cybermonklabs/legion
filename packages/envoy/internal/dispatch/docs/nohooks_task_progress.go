//go:build !testhooks

package docs

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
)

type taskProgressWorker struct{}

func (*testHooks) taskProgressWorker() *taskProgressWorker { return nil }

func (*taskProgressWorker) askedPause() <-chan struct{} { return nil }

func (*taskProgressWorker) roundEnded(TaskProgressCause, bool) {}

func (*taskProgressWorker) holdIfPaused(context.Context) {}

type taskProgressSeams struct{}

func (*taskProgressSeams) loopHooks() duty.WokenHooks { return duty.WokenHooks{} }

func (*taskProgressSeams) runInCount(context.Context, []string) {}

func (*taskProgressSeams) runInPublish(context.Context, pgx.Tx) {}

func (*taskProgressSeams) runPublishWritten(context.Context, pgx.Tx) {}

func (*taskProgressSeams) runRulesOwed() {}

func (*taskProgressSeams) recordTransaction(string, int) taskProgressRecord {
	return taskProgressRecord{}
}

type taskProgressRecord struct{}

func (taskProgressRecord) afterBegin(pgx.Tx) {}

func (taskProgressRecord) afterEnd(error) {}
