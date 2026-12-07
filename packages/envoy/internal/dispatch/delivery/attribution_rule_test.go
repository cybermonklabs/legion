package delivery

import (
	"slices"
	"testing"
	"time"
)

// TestRule8OffersMergedHeadsStoredUnderRule6 holds that rule 8's tie-break reaches
// the merged head rows stored under rule 6. A head judged by the current rule is
// not offered again.
func TestRule8OffersMergedHeadsStoredUnderRule6(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 93)
	// One reading: the heads' stamps. The list offers a merged row by its rule and its null stamp,
	// never by a time.
	checked := time.Now()
	const (
		prior   = 601
		current = 602
	)
	for _, number := range []int{prior, current} {
		head := attributedHeadRow(number, &issue, sourceTitleBody)
		head.State, head.EventAt, head.CheckedAt = "merged", &checked, &checked
		if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
			t.Fatalf("store merged head #%d: %v", number, err)
		}
	}
	// The upsert stamped both heads with AttributionRuleVersion. Restore the older stamp on one.
	if _, err := pool.Exec(ctx, `
		update pull_request_heads set attribution_rule = 6 where repo = 'acme/widgets' and number = $1
	`, prior); err != nil {
		t.Fatalf("stamp merged head #%d with rule 6: %v", prior, err)
	}

	batch, err := ListStalePullRequestHeads(ctx, pool, PullRequestHeadBatch)
	if err != nil {
		t.Fatalf("list the stale heads: %v", err)
	}
	if len(batch) != 1 || batch[0].Repo != "acme/widgets" || batch[0].Number != prior {
		t.Fatalf("stale batch = %+v, want only acme/widgets#%d under rule 6, not #%d under rule %d",
			batch, prior, current, AttributionRuleVersion)
	}
}

// TestARaisedRuleOffersAnOpenRowOnce holds that a raised AttributionRuleVersion reaches an open
// row as it reaches a merged one. No timer reads an open row a read has stamped again, so the
// rule arm offers it, once. A row an older rule judged that a write has also left unread is the
// unread arm's, and the rule arm leaves it out, so one pass does not read it twice; a row the
// current rule judged is in neither.
func TestARaisedRuleOffersAnOpenRowOnce(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 94)
	checked := time.Now()
	const (
		readUnderRule6   = 611
		unreadUnderRule6 = 612
		current          = 613
	)
	for _, number := range []int{readUnderRule6, unreadUnderRule6, current} {
		head := attributedHeadRow(number, &issue, sourceTitleBody)
		head.EventAt, head.CheckedAt = &checked, &checked
		if number == unreadUnderRule6 {
			head.CheckedAt = nil
		}
		if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
			t.Fatalf("store open head #%d: %v", number, err)
		}
	}
	if _, err := pool.Exec(ctx, `
		update pull_request_heads set attribution_rule = 6 where repo = 'acme/widgets' and number = any($1)
	`, []int32{readUnderRule6, unreadUnderRule6}); err != nil {
		t.Fatalf("stamp open heads #%d and #%d with rule 6: %v", readUnderRule6, unreadUnderRule6, err)
	}

	batch, err := ListStalePullRequestHeads(ctx, pool, PullRequestHeadBatch)
	if err != nil {
		t.Fatalf("list the stale heads: %v", err)
	}
	numbers := make([]int, len(batch))
	for index, head := range batch {
		numbers[index] = head.Number
	}
	if want := []int{unreadUnderRule6, readUnderRule6}; !slices.Equal(numbers, want) {
		t.Fatalf("stale batch = %v, want %v: the unread row once, then the row read under rule 6, and not #%d under rule %d",
			numbers, want, current, AttributionRuleVersion)
	}
}

// TestARaisedRuleOffersOpenRowsBeforeTheMergedBacklog holds that the rule half of a pass offers an
// open row an older rule judged before any merged one. An open row's own events stamped it a
// moment ago and a merged row was read long since, so ordered by read time alone the open row
// would wait behind a backlog of RejudgedHeadsPerPass+10 merged rows and miss the first pass.
//
// The negative control is the order by read time alone: the batch is then 50 merged rows.
func TestARaisedRuleOffersOpenRowsBeforeTheMergedBacklog(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 95)
	// One reading, and the two stamps made from it: the open row's read a minute back, the merged
	// rows' thirty days back.
	now := time.Now()
	longAgo, recently := now.Add(-30*24*time.Hour), now.Add(-time.Minute)
	const firstMerged, open = 700, 800
	for number := firstMerged; number < firstMerged+RejudgedHeadsPerPass+10; number++ {
		head := attributedHeadRow(number, &issue, sourceTitleBody)
		head.State, head.EventAt, head.CheckedAt = "merged", &longAgo, &longAgo
		if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
			t.Fatalf("store merged head #%d: %v", number, err)
		}
	}
	head := attributedHeadRow(open, &issue, sourceTitleBody)
	head.EventAt, head.CheckedAt = &recently, &recently
	if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
		t.Fatalf("store open head #%d: %v", open, err)
	}
	if _, err := pool.Exec(ctx, `
		update pull_request_heads set attribution_rule = 6 where repo = 'acme/widgets' and number between $1 and $2
	`, firstMerged, open); err != nil {
		t.Fatalf("stamp the heads with rule 6: %v", err)
	}

	batch, err := ListStalePullRequestHeads(ctx, pool, PullRequestHeadBatch)
	if err != nil {
		t.Fatalf("list the stale heads: %v", err)
	}
	if len(batch) != RejudgedHeadsPerPass || batch[0].Number != open {
		numbers := make([]int, len(batch))
		for index, head := range batch {
			numbers[index] = head.Number
		}
		t.Fatalf("stale batch = %v, want %d rows with the open #%d first, before the merged backlog", numbers, RejudgedHeadsPerPass, open)
	}
}
