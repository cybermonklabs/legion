//go:build testhooks

package store

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/aborttest"
)

// TestADroppedStatementCountsOnTheRequestPoolItRanOn: a request pool copies the system pool's
// configuration, and what became of a statement dropped on it counts under "requests", its name in
// Pool.Stats, and not under "system".
func TestADroppedStatementCountsOnTheRequestPoolItRanOn(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	system := servingPool(t, database)
	requests, err := openRequestPoolAtItsShare(context.Background(), system)
	if err != nil {
		t.Fatalf("open the request pool: %v", err)
	}
	const marker = "dropped on a request pool"
	request := aborttest.Serve(t, func(ctx context.Context) error {
		_, err := requests.Exec(WithViewer(ctx, Viewer{Open: true}), "select pg_sleep(30) /* "+marker+" */")
		return err
	})
	awaitRunning(t, database.Pool, marker, false, 1, request)
	request.End()
	if err := request.Answer(t, "the sleep whose client left"); !cancelRequested(err) {
		t.Fatalf("the sleep whose client left answered %v, want the 57014 of a cancel request", err)
	}
	requireDropped(t, system, "requests", droppedKept)
	requireDropped(t, system, "system")
}
