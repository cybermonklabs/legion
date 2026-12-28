package docs

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// TestTheBlockIndexPassesAgainAfterAPassThatLeftNothingOwed drives the periodic loop itself,
// RunBlockIndexReconciliation, at an interval of this test's own, which replaces both of the loop's
// waits, and asks it for a pass after one that left nothing to do. Every other test of the block
// index calls ReconcileBlockIndex once, drives RunBlockIndexReconciliationOnWake, or needs only the
// periodic loop's first pass, so a periodic loop that made its first pass and then never asked for
// another would pass all of them.
func TestTheBlockIndexPassesAgainAfterAPassThatLeftNothingOwed(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	const interval = 20 * time.Millisecond
	if BlockIndexReconcileInterval != 30*time.Second {
		t.Fatalf("the production interval is %v, want 30s", BlockIndexReconcileInterval)
	}
	indexed := func(document string) bool {
		t.Helper()
		var count int
		if err := database.Pool.QueryRow(context.Background(),
			`select count(*) from document_block_versions where artifact_id = $1 and version is not null`,
			document).Scan(&count); err != nil {
			t.Fatalf("read the block index of %s: %v", document, err)
		}
		return count == 1
	}

	first := createOwedDocument(t, database, service, "CORE-1", "", "first", "# First\n\nA paragraph.\n", "")
	settle(t, database, first)

	leases := storetest.Leases(t, database.Pool)
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		service.RunBlockIndexReconciliation(ctx, leases, interval)
	}()
	testcleanup.Add(t, func() {
		cancel()
		<-stopped
	})

	waitFor(t, 10*time.Second, "the loop's first pass to index the document owed before it started", func() bool {
		return indexed(first)
	})

	second := createOwedDocument(t, database, service, "CORE-2", "", "second", "# Second\n\nAnother paragraph.\n", "")
	settle(t, database, second)
	waitFor(t, 10*time.Second, "a later pass, which no wake asks for, to index the document owed after that pass", func() bool {
		return indexed(second)
	})
}
