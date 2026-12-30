package delivery

import (
	"context"
	"maps"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const wholeReadRepo = "acme/widgets"

func storeWholeReadHead(t *testing.T, ctx context.Context, pool *store.Pool, repo string, number int, state, sha string) {
	t.Helper()
	if _, err := pool.Exec(ctx, `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, event_at)
		values ($1, $2, $3, 'legion/work', 'main', $4, now())`, repo, number, sha, state); err != nil {
		t.Fatalf("store %s#%d %s at %.7s: %v", repo, number, state, sha, err)
	}
}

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

// RequestCIWholeReads names each head's commit on the row of an open pull request that holds it as
// its head, and on no other: not for a commit that is not the head, nor on a closed or merged
// pull request's row, each request of one call judged on its own row.
func TestAWholeReadIsAskedOnlyAtTheCurrentHeadOfAnOpenPullRequest(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	head, former := sha("a"), sha("b")
	storeWholeReadHead(t, ctx, pool, wholeReadRepo, 1, "open", head)
	storeWholeReadHead(t, ctx, pool, wholeReadRepo, 2, "closed", head)
	storeWholeReadHead(t, ctx, pool, wholeReadRepo, 3, "merged", head)
	at := func(sha string) []CIWholeRead {
		return []CIWholeRead{{wholeReadRepo, 1, sha}, {wholeReadRepo, 2, sha}, {wholeReadRepo, 3, sha}}
	}

	if err := RequestCIWholeReads(ctx, pool, at(former)); err != nil {
		t.Fatalf("ask a whole read of #1, #2 and #3 at a commit that is not their head: %v", err)
	}
	for number := 1; number <= 3; number++ {
		if asked, _ := wholeReadRow(t, ctx, pool, wholeReadRepo, number); asked != "" {
			t.Fatalf("#%d asks a whole read of %.7s after a request at a commit that is not its head, want none", number, asked)
		}
	}
	if err := RequestCIWholeReads(ctx, pool, at(head)); err != nil {
		t.Fatalf("ask a whole read of #1, #2 and #3 at their head: %v", err)
	}
	asked, _ := wholeReadRow(t, ctx, pool, wholeReadRepo, 1)
	if asked != head {
		t.Fatalf("the open #1 asks a whole read of %q, want its head %.7s", asked, head)
	}
	for _, number := range []int{2, 3} {
		if asked, _ := wholeReadRow(t, ctx, pool, wholeReadRepo, number); asked != "" {
			t.Fatalf("#%d, no longer open, asks a whole read of %.7s, want none", number, asked)
		}
	}

	if err := RequestCIWholeReads(ctx, pool, []CIWholeRead{{wholeReadRepo, 1, head}}); err != nil {
		t.Fatalf("ask the whole read of #1 again: %v", err)
	}
	var asks int64
	if err := pool.QueryRow(ctx, `
		select ci_read_whole_asks from pull_request_heads where repo = $1 and number = 1`, wholeReadRepo).Scan(&asks); err != nil {
		t.Fatalf("read how many times #1 was asked: %v", err)
	}
	if again, _ := wholeReadRow(t, ctx, pool, wholeReadRepo, 1); again != head || asks != 2 {
		t.Fatalf("asked again, #1 names %q at generation %d, want %.7s at generation 2", again, asks, head)
	}
}

// ClearCIWholeRead clears a request only where it names the commit asked about and the row counts no
// request since the ones the caller read: a read that answers the first of two requests must not
// clear the second, and one that began after both clears both. A clear that finds no such request
// writes nothing.
func TestAWholeReadIsClearedOnlyWhereItNamesTheCommit(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	head, other := sha("c"), sha("d")
	storeWholeReadHead(t, ctx, pool, wholeReadRepo, 4, "open", head)
	if err := RequestCIWholeReads(ctx, pool, []CIWholeRead{{wholeReadRepo, 4, head}}); err != nil {
		t.Fatalf("ask a whole read of #4: %v", err)
	}
	_, version := wholeReadRow(t, ctx, pool, wholeReadRepo, 4)

	unmoved := func(what, commit string, asks int64) {
		t.Helper()
		if err := ClearCIWholeRead(ctx, pool, wholeReadRepo, 4, commit, asks); err != nil {
			t.Fatalf("clear %s: %v", what, err)
		}
		if asked, after := wholeReadRow(t, ctx, pool, wholeReadRepo, 4); asked != head || after != version {
			t.Fatalf("after a clear of %s, #4 names %q at version %s, want %.7s at version %s", what, asked, after, head, version)
		}
	}
	unmoved("a request of another commit", other, 1)

	if err := RequestCIWholeReads(ctx, pool, []CIWholeRead{{wholeReadRepo, 4, head}}); err != nil {
		t.Fatalf("ask the whole read of #4 again: %v", err)
	}
	_, version = wholeReadRow(t, ctx, pool, wholeReadRepo, 4)
	unmoved("the first of two requests", head, 1)

	if err := ClearCIWholeRead(ctx, pool, wholeReadRepo, 4, head, 2); err != nil {
		t.Fatalf("clear both requests of #4: %v", err)
	}
	asked, version := wholeReadRow(t, ctx, pool, wholeReadRepo, 4)
	if asked != "" {
		t.Fatalf("after its clear, #4 names %.7s, want no request", asked)
	}
	if err := ClearCIWholeRead(ctx, pool, wholeReadRepo, 4, head, 2); err != nil {
		t.Fatalf("clear the request of #4 again: %v", err)
	}
	if _, after := wholeReadRow(t, ctx, pool, wholeReadRepo, 4); after != version {
		t.Fatalf("a second clear moved #4 from version %s to %s, want no write", version, after)
	}
}

func TestAWholeReadIsAskedAndClearedWhateverTheCaseOfItsRepository(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const stored = "Acme/Widgets"
	head := sha("e")
	storeWholeReadHead(t, ctx, pool, stored, 5, "open", head)

	if err := RequestCIWholeReads(ctx, pool, []CIWholeRead{{wholeReadRepo, 5, head}}); err != nil {
		t.Fatalf("ask a whole read of %s#5 as %s: %v", stored, wholeReadRepo, err)
	}
	if asked, _ := wholeReadRow(t, ctx, pool, stored, 5); asked != head {
		t.Fatalf("after a request as %s, %s#5 names %q, want its head %.7s", wholeReadRepo, stored, asked, head)
	}
	if err := ClearCIWholeRead(ctx, pool, wholeReadRepo, 5, head, 1); err != nil {
		t.Fatalf("clear the request of %s#5 as %s: %v", stored, wholeReadRepo, err)
	}
	if asked, _ := wholeReadRow(t, ctx, pool, stored, 5); asked != "" {
		t.Fatalf("after a clear as %s, %s#5 names %.7s, want no request", wholeReadRepo, stored, asked)
	}
}

// Of two rows of one pull request stored under two case spellings of its repository, both open at
// one head, the request and its clear land on the row that wins across the spellings, the one the
// CI reconcile reads, whichever spelling the caller names; the other row keeps what it holds.
func TestAWholeReadIsAskedOnTheRowThatWinsAcrossSpellings(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	head := sha("e")
	spellings := []string{"Acme/Widgets", wholeReadRepo}
	for _, repo := range spellings {
		storeWholeReadHead(t, ctx, pool, repo, 5, "open", head)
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

	if err := RequestCIWholeReads(ctx, pool, []CIWholeRead{{loser, 5, head}}); err != nil {
		t.Fatalf("ask a whole read of #5 under %s: %v", loser, err)
	}
	if asked, _ := wholeReadRow(t, ctx, pool, winner, 5); asked != head {
		t.Fatalf("the row under %s names %q, want %.7s", winner, asked, head)
	}
	if asked, _ := wholeReadRow(t, ctx, pool, loser, 5); asked != "" {
		t.Fatalf("the row under %s, which another spelling's row wins over, names %.7s, want none", loser, asked)
	}

	if _, err := pool.Exec(ctx, `update pull_request_heads set ci_read_whole_sha = head_sha, ci_read_whole_asks = 1 where repo = $1 and number = 5`, loser); err != nil {
		t.Fatalf("name the head on the row under %s: %v", loser, err)
	}
	if err := ClearCIWholeRead(ctx, pool, loser, 5, head, 1); err != nil {
		t.Fatalf("clear the request of #5 under %s: %v", loser, err)
	}
	if asked, _ := wholeReadRow(t, ctx, pool, winner, 5); asked != "" {
		t.Fatalf("after the clear, the row under %s names %.7s, want none", winner, asked)
	}
	if asked, _ := wholeReadRow(t, ctx, pool, loser, 5); asked != head {
		t.Fatalf("the clear reached the row under %s, which names %q, want %.7s", loser, asked, head)
	}
}

// HeadsAttributedTo answers each head with the commit its row's whole-read request names, "" for
// none, and the row's count of such requests, in a writer's read of the stored rows and in a
// read-only caller's read with its answers laid on, where a pull request whose head an answer moves
// keeps the request its stored row holds, as the row would keep it had a writer stored that answer.
func TestTheAttributedHeadsCarryTheWholeReadRequest(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 7388)
	at := time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC)
	asked, unasked, moved := sha("1"), sha("2"), sha("3")
	storeAttributedHead(t, ctx, pool, wholeReadRepo, 7, asked, issue, at)
	storeAttributedHead(t, ctx, pool, wholeReadRepo, 8, unasked, issue, at)
	if err := RequestCIWholeReads(ctx, pool, []CIWholeRead{{wholeReadRepo, 7, asked}}); err != nil {
		t.Fatalf("ask a whole read of #7: %v", err)
	}
	type request struct {
		head, asked string
		asks        int64
	}
	requests := func(answers HeadAnswers) map[int]request {
		t.Helper()
		heads, err := NewAttributor().HeadsAttributedTo(ctx, pool, issue, answers, nil, nil)
		if err != nil {
			t.Fatalf("read the heads of %s: %v", issue, err)
		}
		held := map[int]request{}
		for _, head := range heads {
			held[head.Number] = request{head.HeadSHA, head.CIReadWholeSHA, head.CIReadWholeAsks}
		}
		return held
	}

	if got, want := requests(HeadAnswers{}), map[int]request{7: {asked, asked, 1}, 8: {unasked, "", 0}}; !maps.Equal(got, want) {
		t.Fatalf("a writer's read of the heads of %s answers %v, want %v", issue, got, want)
	}

	later := at.Add(time.Minute)
	var answers HeadAnswers
	answers.Add(CommitPulls{Heads: []PullRequestHead{{
		Repo: wholeReadRepo, Number: 7, HeadSHA: moved, HeadRef: "legion/work", BaseRef: "main", State: "open",
		IssueKey: &issue, AttributionComplete: true, EventAt: &later, CheckedAt: &later,
	}}})
	if got, want := requests(answers), map[int]request{7: {moved, asked, 1}, 8: {unasked, "", 0}}; !maps.Equal(got, want) {
		t.Fatalf("a read-only read of the heads of %s with #7 moved to %.7s answers %v, want %v", issue, moved, got, want)
	}
}
