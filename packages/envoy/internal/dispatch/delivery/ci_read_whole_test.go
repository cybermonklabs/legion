package delivery

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// wholeReadRepo is the repository of this file's pull requests.
const wholeReadRepo = "acme/widgets"

// storeWholeReadHead stores repo's pull request number in state at sha, with plain SQL.
func storeWholeReadHead(t *testing.T, ctx context.Context, pool *store.Pool, repo string, number int, state, sha string) {
	t.Helper()
	if _, err := pool.Exec(ctx, `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, event_at)
		values ($1, $2, $3, 'legion/work', 'main', $4, now())`, repo, number, sha, state); err != nil {
		t.Fatalf("store %s#%d %s at %.7s: %v", repo, number, state, sha, err)
	}
}

// askWholeRead names the head of the row stored under repo of pull request number as its
// whole-read request, with plain SQL.
func askWholeRead(t *testing.T, ctx context.Context, pool *store.Pool, repo string, number int) {
	t.Helper()
	if _, err := pool.Exec(ctx, `update pull_request_heads set ci_read_whole_sha = head_sha where repo = $1 and number = $2`, repo, number); err != nil {
		t.Fatalf("name the head of %s#%d as its whole-read request: %v", repo, number, err)
	}
}

// wholeReadRow is what the row stored under repo holds of pull request number's whole-read request:
// the commit it names, "" for none, and the row's version (xmin), which moves at each write of it.
func wholeReadRow(t *testing.T, ctx context.Context, pool *store.Pool, repo string, number int) (asked, version string) {
	t.Helper()
	var named *string
	if err := pool.QueryRow(ctx, `
		select ci_read_whole_sha, xmin::text from pull_request_heads where repo = $1 and number = $2`, repo, number).Scan(&named, &version); err != nil {
		t.Fatalf("read the request of %s#%d: %v", repo, number, err)
	}
	if named != nil {
		asked = *named
	}
	return asked, version
}

// ClearCIWholeRead clears a request only where it names the commit asked about, and a clear of
// a request that names another commit, or of none, writes nothing.
func TestAWholeReadIsClearedOnlyWhereItNamesTheCommit(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	head, other := sha("c"), sha("d")
	storeWholeReadHead(t, ctx, pool, wholeReadRepo, 4, "open", head)
	askWholeRead(t, ctx, pool, wholeReadRepo, 4)
	_, version := wholeReadRow(t, ctx, pool, wholeReadRepo, 4)

	if err := ClearCIWholeRead(ctx, pool, wholeReadRepo, 4, other); err != nil {
		t.Fatalf("clear a request of another commit: %v", err)
	}
	if asked, after := wholeReadRow(t, ctx, pool, wholeReadRepo, 4); asked != head || after != version {
		t.Fatalf("after a clear of %.7s, #4 names %q at version %s, want %.7s at version %s", other, asked, after, head, version)
	}

	if err := ClearCIWholeRead(ctx, pool, wholeReadRepo, 4, head); err != nil {
		t.Fatalf("clear the request of #4: %v", err)
	}
	asked, version := wholeReadRow(t, ctx, pool, wholeReadRepo, 4)
	if asked != "" {
		t.Fatalf("after its clear, #4 names %.7s, want no request", asked)
	}
	if err := ClearCIWholeRead(ctx, pool, wholeReadRepo, 4, head); err != nil {
		t.Fatalf("clear the request of #4 again: %v", err)
	}
	if _, after := wholeReadRow(t, ctx, pool, wholeReadRepo, 4); after != version {
		t.Fatalf("a second clear moved #4 from version %s to %s, want no write", version, after)
	}
}

// Of two rows of one pull request stored under two case spellings of its repository, both open at
// one head and both asking a whole read of it, a clear under the spelling whose row loses lands on
// the row that wins across the spellings, the one the CI reconcile reads; the other row keeps its
// request.
func TestAWholeReadIsClearedOnTheRowThatWinsAcrossSpellings(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	head := sha("e")
	spellings := []string{"Acme/Widgets", wholeReadRepo}
	for _, repo := range spellings {
		storeWholeReadHead(t, ctx, pool, repo, 5, "open", head)
		askWholeRead(t, ctx, pool, repo, 5)
	}
	var winner string
	if err := pool.QueryRow(ctx, `
		select repo from pull_request_heads where lower(repo) = lower($1) and number = 5 order by repo limit 1`, wholeReadRepo).Scan(&winner); err != nil {
		t.Fatalf("read the row that wins: %v", err)
	}
	loser := spellings[0]
	if loser == winner {
		loser = spellings[1]
	}

	if err := ClearCIWholeRead(ctx, pool, loser, 5, head); err != nil {
		t.Fatalf("clear the request of #5 under %s: %v", loser, err)
	}
	if asked, _ := wholeReadRow(t, ctx, pool, winner, 5); asked != "" {
		t.Fatalf("after the clear, the row under %s names %.7s, want none", winner, asked)
	}
	if asked, _ := wholeReadRow(t, ctx, pool, loser, 5); asked != head {
		t.Fatalf("the clear reached the row under %s, which names %q, want %.7s", loser, asked, head)
	}
}
