package delivery

import (
	"context"
	"errors"
	"maps"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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
// pull request's row, each request of one call judged on its own row. Asked again, it writes
// nothing, so the row keeps its version.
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
	asked, version := wholeReadRow(t, ctx, pool, wholeReadRepo, 1)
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
	if again, after := wholeReadRow(t, ctx, pool, wholeReadRepo, 1); again != head || after != version {
		t.Fatalf("asked again, #1 names %q at version %s, want %.7s at version %s: no write", again, after, head, version)
	}
}

// ClearCIWholeRead clears a request only where it names the commit asked about, and a clear of
// a request that names another commit, or of none, writes nothing.
func TestAWholeReadIsClearedOnlyWhereItNamesTheCommit(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	head, other := sha("c"), sha("d")
	storeWholeReadHead(t, ctx, pool, wholeReadRepo, 4, "open", head)
	if err := RequestCIWholeReads(ctx, pool, []CIWholeRead{{wholeReadRepo, 4, head}}); err != nil {
		t.Fatalf("ask a whole read of #4: %v", err)
	}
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

	if _, err := pool.Exec(ctx, `update pull_request_heads set ci_read_whole_sha = head_sha where repo = $1 and number = 5`, loser); err != nil {
		t.Fatalf("name the head on the row under %s: %v", loser, err)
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

func TestAWholeReadIsAskedOfAHeadThatItsAskerMayNotSee(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	pool, requests, ctx := database.Pool, storetest.Request(t, database).Pool, t.Context()
	issue := seedHeadIssue(t, ctx, pool, 7389)
	limited := store.WithViewer(ctx, store.Viewer{Person: "limited@example.com", Sees: []string{"GDGT"}})
	declared := []store.OwnerRule{store.OwnerStoresPullRequestHeads}
	head := sha("f")
	for index, row := range []struct {
		name    string
		rules   []store.OwnerRule
		ask     func(context.Context, *store.Pool, []CIWholeRead) error
		refusal error
		asked   string
	}{
		{"one statement", declared, RequestCIWholeReads, nil, head},
		{"a transaction", declared, RequestCIWholeReadsInTransaction, nil, head},
		{"one statement of a route that does not declare the rule", nil, RequestCIWholeReads, store.ErrOwnerRuleNotDeclared, ""},
		{"a transaction of a route that does not declare the rule", nil, RequestCIWholeReadsInTransaction, store.ErrOwnerRuleNotDeclared, ""},
		{"control, the statement as the asker", declared, func(ctx context.Context, requests *store.Pool, reads []CIWholeRead) error {
			repos, numbers, shas := wholeReadColumns(reads)
			_, err := requests.Exec(ctx, requestWholeReads, repos, numbers, shas)
			return err
		}, nil, ""},
	} {
		number := 9 + index
		storeAttributedHead(t, ctx, pool, wholeReadRepo, number, head, issue, time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC))
		asker := store.WithOwnerRules(limited, row.name, row.rules)
		var seen int
		if err := requests.QueryRow(asker, `select count(*) from pull_request_heads where number = $1`, number).Scan(&seen); err != nil || seen != 0 {
			t.Fatalf("%s: the asker reads %d rows of #%d, %v; want none", row.name, seen, number, err)
		}
		if err := row.ask(asker, requests, []CIWholeRead{{wholeReadRepo, number, head}}); !errors.Is(err, row.refusal) {
			t.Errorf("%s: %v, want %v", row.name, err, row.refusal)
		}
		if asked, _ := wholeReadRow(t, ctx, pool, wholeReadRepo, number); asked != row.asked {
			t.Errorf("%s: #%d asks a whole read of %q, want %q", row.name, number, asked, row.asked)
		}
	}
}

// HeadsAttributedTo answers each head with the commit its row's whole-read request names, "" for
// none, in a writer's read of the stored rows and in a read-only caller's read with its answers
// laid on, where a pull request whose head an answer moves keeps the request its stored row holds,
// as the row would keep it had a writer stored that answer.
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
	requests := func(answers HeadAnswers) map[int][2]string {
		t.Helper()
		heads, err := NewAttributor().HeadsAttributedTo(ctx, pool, issue, answers, nil, nil)
		if err != nil {
			t.Fatalf("read the heads of %s: %v", issue, err)
		}
		held := map[int][2]string{}
		for _, head := range heads {
			held[head.Number] = [2]string{head.HeadSHA, head.CIReadWholeSHA}
		}
		return held
	}

	if got, want := requests(HeadAnswers{}), map[int][2]string{7: {asked, asked}, 8: {unasked, ""}}; !maps.Equal(got, want) {
		t.Fatalf("a writer's read of the heads of %s answers %v, want %v", issue, got, want)
	}

	later := at.Add(time.Minute)
	var answers HeadAnswers
	answers.Add(CommitPulls{Heads: []PullRequestHead{{
		Repo: wholeReadRepo, Number: 7, HeadSHA: moved, HeadRef: "legion/work", BaseRef: "main", State: "open",
		IssueKey: &issue, AttributionComplete: true, EventAt: &later, CheckedAt: &later,
	}}})
	if got, want := requests(answers), map[int][2]string{7: {moved, asked}, 8: {unasked, ""}}; !maps.Equal(got, want) {
		t.Fatalf("a read-only read of the heads of %s with #7 moved to %.7s answers %v, want %v", issue, moved, got, want)
	}
}
