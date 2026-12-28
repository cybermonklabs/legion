package delivery

import (
	"context"
	"maps"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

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

	if _, err := pool.Exec(ctx, `update pull_request_heads set ci_read_whole_sha = null where number = 5`); err != nil {
		t.Fatalf("clear both rows' requests: %v", err)
	}
	if err := OweCIWholeRead(ctx, pool, CIWholeRead{loser, 5, head}); err != nil {
		t.Fatalf("owe #5 its whole read under %s: %v", loser, err)
	}
	won, _ := wholeReadRow(t, ctx, pool, winner, 5)
	if lost, _ := wholeReadRow(t, ctx, pool, loser, 5); won != head || lost != "" {
		t.Fatalf("owed under %s, the row under %s names %q and the row under %s %q, want the winner's alone to name %.7s", loser, winner, won, loser, lost, head)
	}
}

func TestAHeadIsOwedAWholeReadOnTheOpenRowThatHoldsIt(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	head, other := sha("f"), sha("0")
	const parent, spelled = "acme-upstream/widgets", "Acme/Widgets"
	owed := func(repo string, number int) (marked bool, version pgtype.Int8) {
		t.Helper()
		if err := pool.QueryRow(ctx, `
			select coalesce(ci_read_whole_sha = head_sha and ci_read_sha is null and ci_record_expires_at = '-infinity', false), ci_head_version
			from pull_request_heads where repo = $1 and number = $2`, repo, number).Scan(&marked, &version); err != nil {
			t.Fatalf("read the row of %s#%d: %v", repo, number, err)
		}
		return marked, version
	}
	for _, row := range []struct {
		name, stored, state, head, via string
		number                         int
		marked                         bool
	}{
		{name: "an open row that holds the commit", number: 20, stored: wholeReadRepo, state: "open", head: head, marked: true},
		{name: "a closed row", number: 21, stored: wholeReadRepo, state: "closed", head: head},
		{name: "a row that moved on", number: 22, stored: wholeReadRepo, state: "open", head: other},
		{name: "a row read through the repository", number: 23, stored: parent, via: spelled, state: "open", head: head, marked: true},
	} {
		storeWholeReadHead(t, ctx, pool, row.stored, row.number, row.state, row.head)
		if _, err := pool.Exec(ctx, `update pull_request_heads set read_via = nullif($3, ''), ci_read_sha = head_sha, ci_read_version = ci_head_version,
			ci_record_expires_at = now() + interval '1 day' where repo = $1 and number = $2`, row.stored, row.number, row.via); err != nil {
			t.Fatalf("stamp %s: %v", row.name, err)
		}
		_, before := owed(row.stored, row.number)
		if err := OweCIWholeRead(ctx, pool, CIWholeRead{wholeReadRepo, row.number, head}); err != nil {
			t.Fatalf("owe %s its whole read: %v", row.name, err)
		}
		marked, after := owed(row.stored, row.number)
		if marked != row.marked || (after != before) != row.marked {
			t.Fatalf("%s is owed a whole read %t, its version %v after %v, want owed %t and a new version only then", row.name, marked, after.Int64, before.Int64, row.marked)
		}
		if !row.marked {
			continue
		}

		if err := ClearCIWholeRead(ctx, pool, row.stored, row.number, head); err != nil {
			t.Fatalf("clear the request of %s as a settle does: %v", row.name, err)
		}
		if err := EndCIWholeRead(ctx, pool, CIWholeRead{row.stored, row.number, head}, before); err != nil {
			t.Fatalf("end the request of %s for a read of the version before: %v", row.name, err)
		}
		if marked, version := owed(row.stored, row.number); !marked || version != after {
			t.Fatalf("after a settle's clear and the end of a read that began before, %s is owed its whole read %t at version %v, want it owed at %v", row.name, marked, version.Int64, after.Int64)
		}
		if err := EndCIWholeRead(ctx, pool, CIWholeRead{row.stored, row.number, head}, after); err != nil {
			t.Fatalf("end the request of %s for a read of its version: %v", row.name, err)
		}
		asked, _ := wholeReadRow(t, ctx, pool, row.stored, row.number)
		var passed bool
		if err := pool.QueryRow(ctx, `select coalesce(ci_record_expires_at = '-infinity', false) from pull_request_heads where repo = $1 and number = $2`,
			row.stored, row.number).Scan(&passed); err != nil {
			t.Fatalf("read the deadline of %s: %v", row.name, err)
		}
		if asked != "" || passed != (row.via == "") {
			t.Fatalf("after the end of its whole read %s asks one of %q and its deadline is passed for good %t, want none asked, and the deadline only for the reconcile's stamp to move", row.name, asked, passed)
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
