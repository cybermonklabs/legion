package delivery

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverydata"
)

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
		head := attributedHeadRow(number, &issue, deliverydata.AttributionSourceTitleBody)
		head.EventAt, head.CheckedAt = &checked, &checked
		if number == unreadUnderRule6 {
			head.CheckedAt = nil
		}
		if number == current {
			head = withReadInputs(head)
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
		t.Fatalf("stale batch = %v, want %v: the unread row once, then the row read under rule 6, and not #%d, read under rule %d with its read inputs stored",
			numbers, want, current, AttributionRuleVersion)
	}
}

func TestARaisedRuleOffersOpenRowsBeforeTheMergedBacklog(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 95)
	now := time.Now()
	longAgo, recently := now.Add(-30*24*time.Hour), now.Add(-time.Minute)
	const firstMerged, open = 700, 800
	for number := firstMerged; number < firstMerged+RejudgedHeadsPerPass+10; number++ {
		head := attributedHeadRow(number, &issue, deliverydata.AttributionSourceTitleBody)
		head.State, head.EventAt, head.CheckedAt = "merged", &longAgo, &longAgo
		if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
			t.Fatalf("store merged head #%d: %v", number, err)
		}
	}
	head := attributedHeadRow(open, &issue, deliverydata.AttributionSourceTitleBody)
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
