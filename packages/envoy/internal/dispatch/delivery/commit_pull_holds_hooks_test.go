//go:build testhooks

package delivery

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A head write is a step of store.Pool.InBackground (main's #18428). While it opens its transaction
// it only tries the lock of the head row (store.ReadLockedRows, with `nowait` as store.LockRows), so
// behind a row that another transaction holds it waits for its turn in memory, not in Postgres's
// line, and opens again once the row is free.
func TestAHeadWriteEndsAHoldRecordedWhileItWaitsForTheHeadRow(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const repo, number = "acme/widgets", 642
	const sha = "2222222222222222222222222222222222222222"
	now := time.Now()
	earlier := now.Add(-time.Minute)
	head := PullRequestHead{
		Repo: repo, Number: number, HeadSHA: "1111111111111111111111111111111111111111",
		HeadRef: "topic", BaseRef: "main", State: "open",
		AttributionSource: string(sourceNone), AttributionComplete: true,
		URL: fmt.Sprintf("https://github.com/%s/pull/%d", repo, number), EventAt: &earlier,
	}
	if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
		t.Fatal(err)
	}
	requireHolds(t, ctx, pool, "before the writers start")

	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	release := sync.OnceFunc(func() { rollbackOnItsOwnContext(ctx, holder) })
	defer release()
	if err := holder.QueryRow(ctx, `select repo from pull_request_heads where repo = $1 and number = $2 for no key update`,
		repo, number).Scan(nil); err != nil {
		t.Fatalf("hold the row of %s#%d: %v", repo, number, err)
	}
	writer, _ := oneConnectionPool(t, pool)
	head.HeadSHA, head.EventAt = sha, &now
	written := make(chan error, 1)
	exited := make(chan struct{})
	writeCtx := testwait.Context(t)
	go func() {
		defer close(exited)
		written <- UpsertPullRequestHead(writeCtx, writer, nil, head)
	}()
	defer func() {
		release()
		testwait.ReceiveInCleanup(t, "the head writer to exit", exited)
	}()
	if early, answered := storetest.AwaitWriterInMemory(t, &store.Store{Pool: writer}, "the head write", written); answered {
		t.Fatalf("the head write answered %v before waiting on its row", early)
	}
	if err := RecordCommitPullAnswered(ctx, pool, repo, sha, now.Add(CommitPullHeldMost), now, false); err != nil {
		t.Fatalf("record an answer while the head writer waits: %v", err)
	}
	requireHolds(t, ctx, pool, "while the head writer waits", [2]string{repo, sha})

	release()
	if err := testwait.Receive(t, "the head write after its row was released", written); err != nil {
		t.Fatal(err)
	}
	if row, found := readParentRow(t, ctx, pool, repo, number); !found || row.headSHA != sha {
		t.Fatalf("head of %s#%d is %s (found %t), want %s", repo, number, row.headSHA, found, sha)
	}
	requireHolds(t, ctx, pool, "after the head write")
}
