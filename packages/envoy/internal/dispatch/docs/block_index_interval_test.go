package docs

import (
	"context"
	"testing"
	"time"
)

// A tick of the block index that left nothing owed asks for the next one BlockIndexReconcileInterval
// later. Production starts the loop with a zero interval (the server's DISPATCH_TEST_LEASE_INTERVAL
// is unset), and with a zero interval the loop waits what its tick asks for
// (runReconcileAfterEachPass), so this wait is production's pace. The pace test drives the loop at
// an interval of its own, which replaces this wait, so without this test a tick could ask for any
// wait - an hour, a millisecond - and no test of this package would read it.
func TestABlockIndexTickThatLeftNothingOwedAsksForTheProductionInterval(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	if BlockIndexReconcileInterval != 30*time.Second {
		t.Fatalf("the production interval is %v, want 30s", BlockIndexReconcileInterval)
	}
	document := createOwedDocument(t, database, service, "CORE-1", "", "owed", "# Owed\n\nA paragraph.\n", "")
	settle(t, database, document)

	ctx := context.Background()
	var cursors BlockIndexCursors
	var logged BlockIndexTick
	liveAhead := liveAheadDocuments{}
	tick := func() time.Duration {
		t.Helper()
		var wait time.Duration
		wait, cursors = service.blockIndexTick(ctx, cursors, liveAhead, &logged)
		return wait
	}
	const passes = 10
	wait := tick()
	for pass := 1; wait == blockIndexStep; pass++ {
		if pass == passes {
			t.Fatalf("%d ticks in a row asked for the step of %v, as if a batch were full, with one document owed", passes, blockIndexStep)
		}
		wait = tick()
	}
	if wait != BlockIndexReconcileInterval {
		t.Fatalf("the tick that indexed the one owed document asks to wait %v, want the interval %v: no batch was full", wait, BlockIndexReconcileInterval)
	}
	var version *int
	if err := database.Pool.QueryRow(ctx, `select version from document_block_versions where artifact_id = $1`, document).Scan(&version); err != nil {
		t.Fatalf("read the block index of %s: %v", document, err)
	}
	if version == nil {
		t.Fatalf("%s is still owed a block index after the tick that asked for the interval", document)
	}
	if wait := tick(); wait != BlockIndexReconcileInterval {
		t.Fatalf("a tick that found nothing owed asks to wait %v, want the interval %v", wait, BlockIndexReconcileInterval)
	}
}
