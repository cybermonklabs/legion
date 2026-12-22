package delivery

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A failed read of a claimed pull request's head row owes the window a retry of the claim
// (windowClaimRetryOwed), an upsert of the pull request's pull_request_link_reads row, which a head
// write of any process writes under the pull request's head link key and holds to its commit. The
// retry holds that key before its transaction begins, so while a head write holds it the retry waits
// outside any transaction past several session-level tries, and every sample of its backend shows
// the key's hold statement and no transaction older than one try (storetest.HoldPastTries). Once the
// key is given back it writes the retry. The holder takes the key once the read has reached GitHub,
// whose answer fails it: the read's own wait for the key comes before that and is not the retry's.
// The holder writes no link read row, since the witness holds that table's writes back as it lets
// the key go, and a row of the holder's own would keep it from doing so.
func TestAFailedReadsClaimRetryWaitsForTheHeadLinkKeyOutsideItsTransaction(t *testing.T) {
	// Not parallel: storetest.HoldPastTries checks storetest.HeldWaitTransactionBound, a wall-clock
	// bound of 2.25 s, over the 5.5 s HeldWaitSpan.
	const repo = "acme/widgets"
	const number = 20
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	ctx := t.Context()
	seedWindowRepository(t, ctx, r.pool)
	seedLinkIssues(t, ctx, r.pool, 1)
	a := windowAttributor().WithMergeBotClaims([]string{repo})
	r.WithHeads(a, nil).WithEveryPullRequest([]string{repo})
	first := windowTestStart.Truncate(time.Second)
	pull := linkTestPull(number, "fix: see LINK-1")
	pull["body"], pull["updated_at"] = "Dispatch: LINK-1", first.Format(time.RFC3339)
	fake.mu.Lock()
	fake.rest[number] = pull
	fake.mu.Unlock()
	if err := a.RefreshPullRequestHead(ctx, r.pool, r.github, nil, nil, repo, number, first); err != nil {
		t.Fatal(err)
	}
	windowRepo, err := settingRepo(repo)
	if err != nil {
		t.Fatal(err)
	}
	failed := first.Add(time.Second)
	reached, proceed := make(chan struct{}), make(chan struct{})
	var once sync.Once
	release := sync.OnceFunc(func() { close(proceed) })
	t.Cleanup(release)
	fake.mu.Lock()
	fake.restRefused = true
	fake.beforeREST = func() {
		once.Do(func() { close(reached) })
		<-proceed
	}
	fake.mu.Unlock()
	shared := r.pool
	writer, pid := oneConnectionPool(t, shared)
	r.pool = writer
	key := refs.PullRequestHeadKey(repo, number)
	next := windowGitHubPull{Number: number, Head: "head-20", HeadRef: "branch-20", BaseRef: "main", UpdatedAt: &failed}
	answered := make(chan error, 1)
	go func() {
		answered <- r.headRow(context.Background(), windowRepo, next, true, true, new(windowPassCost))
	}()
	<-reached
	err, samples := storetest.HoldPastTries(t, &store.Store{Pool: shared}, pid, storetest.HeldKey(key).Writing("pull_request_link_reads"), func() error {
		release()
		return <-answered
	})
	samples.RequireOutside(t, key.Session)
	if err != nil {
		t.Fatalf("the failed read once the key was given back: %v", err)
	}
	var owed bool
	if err := shared.QueryRow(ctx, `select exists (select from pull_request_link_reads where repo = lower($1) and number = $2)`, repo, number).Scan(&owed); err != nil {
		t.Fatal(err)
	}
	if !owed {
		t.Fatal("the failed read owes the window no retry of the claim once the key was given back")
	}
}
