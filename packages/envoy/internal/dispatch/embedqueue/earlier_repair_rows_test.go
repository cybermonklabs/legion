package embedqueue

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// An owner repair of a build before 20261215120225 holds its owner's rows FOR SHARE for its whole
// transaction. A claim's renewal and a retry of such a row write nothing to it and return without
// waiting for the repair, and the row keeps what it held; once the repair has ended, a renewal
// writes it.
func TestARenewalAndARetryBesideAnEarlierRepairsRowWaitForNothing(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seedIssue(t, database, "MVRR", "MVRR-1", "An issue an earlier repair holds")
	deps := Deps{Store: database, Embedder: &fakeEmbedder{}}
	claimed, _, err := scanPending(ctx, deps)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("scanPending = %v, %v; want the one row", claimed, err)
	}
	state := func() string {
		var held string
		if err := database.Pool.QueryRow(ctx, `select next_attempt_at::text || ' ' || attempt_count from embeddings where kind = 'issue' and id = 'MVRR-1'`).Scan(&held); err != nil {
			t.Fatal(err)
		}
		return held
	}
	before := state()
	repair, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer repair.Rollback(ctx)
	mustExec(t, repair, `select 1 from embeddings where kind = 'issue' and id = 'MVRR-1' for share`)
	started := time.Now()
	if err := extendClaim(ctx, deps, claimed); err != nil {
		t.Fatalf("the renewal beside the repair: %v", err)
	}
	retryPending(ctx, deps, claimed, false)
	if took := time.Since(started); took > time.Second {
		t.Errorf("the renewal and the retry beside the repair took %s, want no wait", took)
	}
	if after := state(); after != before {
		t.Fatalf("the row the repair holds went from %q to %q, want it as it was", before, after)
	}
	if err := repair.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := extendClaim(ctx, deps, claimed); err != nil {
		t.Fatalf("the renewal once the repair ended: %v", err)
	}
	if after := state(); after == before {
		t.Fatal("the renewal once the repair ended wrote nothing")
	}
}
