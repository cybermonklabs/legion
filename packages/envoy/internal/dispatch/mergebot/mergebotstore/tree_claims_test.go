package mergebotstore_test

import (
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
)

func TestTreeStepClaimSharesDatabaseTimeAcrossPods(t *testing.T) {
	t.Parallel()
	first, pool := openStore(t)
	second := mergebotstore.New(pool)
	var grants atomic.Int32
	var wg sync.WaitGroup
	for _, pod := range []*mergebotstore.Store{first, second} {
		wg.Go(func() {
			granted, err := pod.ClaimTreeStep(t.Context(), "acme/tree-claims", mergebot.StepInterval)
			if err != nil {
				t.Error(err)
			}
			if granted {
				grants.Add(1)
			}
		})
	}
	wg.Wait()
	if grants.Load() != 1 {
		t.Fatalf("overlapping pods got %d grants, want 1", grants.Load())
	}
	if granted, err := second.ClaimTreeStep(t.Context(), "acme/tree-claims", mergebot.StepInterval); err != nil || granted {
		t.Fatalf("second poll inside interval=%t error=%v", granted, err)
	}
	if granted, err := second.ClaimTreeStep(t.Context(), "acme/another-repo", mergebot.StepInterval); err != nil || !granted {
		t.Fatalf("another repository=%t error=%v", granted, err)
	}
	if _, err := pool.Exec(t.Context(), `update merge_bot_marks set claimed_at=clock_timestamp()-2*$2::bigint*interval '1 microsecond' where repo=$1 and kind='tree_claim'`, "acme/tree-claims", mergebot.StepInterval.Microseconds()); err != nil {
		t.Fatal(err)
	}
	if granted, err := second.ClaimTreeStep(t.Context(), "acme/tree-claims", mergebot.StepInterval); err != nil || !granted {
		t.Fatalf("poll after database expiry=%t error=%v", granted, err)
	}
}
