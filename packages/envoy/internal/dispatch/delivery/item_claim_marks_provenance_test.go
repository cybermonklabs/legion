package delivery

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestItemClaimMarksRawIdentityMoveKeepsBothItemsHeadProvenance(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	claimMarkExec(t, database.Pool, `insert into pull_request_heads (repo,number,head_sha,head_ref,base_ref,state)
		values ('Acme/Original.git', 17, 'original-head', 'original-branch', 'main', 'open')`)
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	claimMarkExec(t, holder, refs.PullRequestHeadLock, "acme/original", 17)
	claimMarkExec(t, holder, refs.PullRequestHeadLock, "acme/moved", 18)
	claimMarkExec(t, database.Pool, `update pull_request_heads set repo = 'Acme/Moved.git', number = 18,
		head_sha = 'moved-head', head_ref = 'moved-branch' where repo = 'Acme/Original.git' and number = 17`)
	claimMarkExec(t, database.Pool, `delete from pull_request_heads where repo = 'Acme/Moved.git' and number = 18`)
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := database.SettleItemClaimMarks(ctx, ""); err != nil {
		t.Fatal(err)
	}
	for _, want := range []struct {
		repo, sha, branch string
		number            int
	}{
		{"acme/original", "original-head", "original-branch", 17},
		{"acme/moved", "moved-head", "moved-branch", 18},
	} {
		var found bool
		if err := database.Pool.QueryRow(ctx, `select exists (select from pull_request_item_heads
			where repo = $1 and number = $2 and head_sha = $3 and head_ref = $4)`, want.repo, want.number, want.sha, want.branch).Scan(&found); err != nil || !found {
			t.Fatalf("retained %s#%d %s/%s=%t error=%v", want.repo, want.number, want.sha, want.branch, found, err)
		}
	}
}

func TestItemClaimMarksAnUnseenLowerIDRetainsItsHeadAfterALaterObservation(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	late, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = late.Rollback(context.Background()) }()
	claimMarkExec(t, late, `insert into pull_request_item_claim_marks (repo,number,head_sha,head_ref)
		values ('acme/late', 4, 'late-old-head', 'old-branch')`)
	claimMarkExec(t, database.Pool, `insert into pull_request_item_claim_marks (repo,number,head_sha,head_ref)
		values ('acme/late', 4, 'seen-new-head', 'new-branch')`)
	if err := database.SettleItemClaimMarks(ctx, ""); err != nil {
		t.Fatal(err)
	}
	if err := late.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if n := claimMarkCount(t, database.Pool); n != 1 {
		t.Fatalf("late lower-ID mark count=%d, want one", n)
	}
	if err := database.SettleItemClaimMarks(ctx, ""); err != nil {
		t.Fatal(err)
	}
	var heads []string
	if err := database.Pool.QueryRow(ctx, `select array_agg(head_sha order by head_sha) from pull_request_item_heads
		where repo = 'acme/late' and number = 4`).Scan(&heads); err != nil || !slices.Equal(heads, []string{"late-old-head", "seen-new-head"}) {
		t.Fatalf("retained heads=%v error=%v, want both late and seen provenance", heads, err)
	}
}

func TestItemClaimMarksDeferredOwnHeadInsertDeleteRetainsCanonicalOwnKeys(t *testing.T) {
	t.Parallel()
	rig := newItemProtectionRig(t)
	holder, err := rig.pool.Begin(rig.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	claimMarkExec(t, holder, refs.PullRequestHeadLock, gadgetsRepo, 905)
	claimMarkExec(t, rig.pool, `insert into pull_request_heads (repo,number,head_sha,head_ref,base_ref,state,issue_key,attribution_source)
		values ($1, 905, 'own-deferred', 'hidden-work', 'main', 'open', $2, 'title')`, gadgetsRepo, hiddenIssue)
	claimMarkExec(t, rig.pool, `delete from pull_request_heads where repo = $1 and number = 905`, gadgetsRepo)
	if err := holder.Rollback(rig.ctx); err != nil {
		t.Fatal(err)
	}
	if err := (&store.Store{Pool: rig.pool}).SettleItemClaimMarks(rig.ctx, ""); err != nil {
		t.Fatal(err)
	}
	var keys []string
	if err := rig.pool.QueryRow(rig.ctx, `select own_issue_keys from pull_request_items where repo = $1 and number = 905`, gadgetsRepo).Scan(&keys); err != nil || !slices.Equal(keys, []string{hiddenIssue}) {
		t.Fatalf("retained own keys=%v error=%v, want [%s]", keys, err, hiddenIssue)
	}
}
