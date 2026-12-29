//go:build testhooks

package api

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A queue of rows that one full batch cannot write inside the statement_timeout is empty after one
// pass of the worker, which ends in a rest. The limit ends every batch of more than one row here, so
// the pass goes on with one row at once and arms no retry. The store's clock stands still, so the
// batches grow however slow the machine is. A trigger raises the limit's error
// (seedSearchItemsTheLimitEnds), since a real limit short enough for a test also ends other
// statements on a busy machine.
//
// Negative control: a worker that always takes a full batch has its first batch ended, keeps the
// seven rows queued and arms its retry.
func TestAWorkerPassDrainsRowsOneFullBatchCannotWrite(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	database.SetClockForTest(clocktest.New(time.Unix(0, 0).UTC()))
	const rows = 7
	seedSearchItemsTheLimitEnds(t, database, 1, strings.Split("slow"+strings.Repeat(",slow", rows-1), ",")...)
	wake := make(chan struct{}, 1)
	run := runWokenLoop(t, func(context.Context) duty.WokenLoop {
		return searchItemsWorker(database, wake, clocktest.New(time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)))
	})
	run.Next(t, "the worker's wait before its boot pass")
	if rest := run.Next(t, "the worker's wait after its boot pass"); rest.OK || rest.Passes != 1 {
		t.Errorf("after its boot pass the worker waits %+v, want a rest after one pass and no retry", rest)
	}
	var queued, written int
	var ended bool
	if err := database.Pool.QueryRow(testwait.Context(t), `select (select count(*) from search_items_queue), (select count(*) from search_items where kind = 'comment'),
		(select is_called from batches_the_limit_ended)`).Scan(&queued, &written, &ended); err != nil {
		t.Fatal(err)
	}
	if !ended {
		t.Error("the limit ended no batch of the pass, want one of two rows ended")
	}
	if queued != 0 || written != rows {
		t.Errorf("after one pass the queue holds %d rows and search_items %d comments, want 0 and %d", queued, written, rows)
	}
}
