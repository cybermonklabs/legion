package embedqueue

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// An owner repair of a build before 20261215120225 holds its owner's rows FOR SHARE for its whole
// transaction. A claim's renewal and a retry of such a row write its claim alone
// (embeddings_claims), so beside the repair they return without waiting for it, the row of
// embeddings keeps its version, and the claim holds the retry's attempt.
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
	version := func() string {
		var held string
		if err := database.Pool.QueryRow(ctx, `select ctid::text || ' ' || xmin::text from embeddings where kind = 'issue' and id = 'MVRR-1'`).Scan(&held); err != nil {
			t.Fatal(err)
		}
		return held
	}
	before := version()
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
	if retryPending(ctx, deps, claimed, false) {
		t.Fatal("the retry beside the repair is blocked")
	}
	if took := time.Since(started); took > time.Second {
		t.Errorf("the renewal and the retry beside the repair took %s, want no wait", took)
	}
	if after := version(); after != before {
		t.Errorf("the row the repair holds went from version %q to %q, want it as it was", before, after)
	}
	if claim, found := claimOf(t, database, "issue", "MVRR-1"); !found || claim.attempts != claimed[0].attempts+1 {
		t.Errorf("beside the repair the row's claim is %+v (found %t), want the retry's attempt %d", claim, found, claimed[0].attempts+1)
	}
}
