package delivery

import (
	"testing"
)

func TestPullRequestUpsertKeepsIdempotencyAcrossTransactionBoundary(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	pr := DeliveryPullRequest{Repo: "acme/widgets", Number: 8105, Title: "first", URL: "https://github.com/acme/widgets/pull/8105", Author: "alice"}
	for range 2 {
		if err := UpsertPullRequest(ctx, pool, pr); err != nil {
			t.Fatal(err)
		}
	}
	if got := count(t, ctx, pool, `select count(*) from delivery_pull_requests where repo=$1 and number=$2`, pr.Repo, pr.Number); got != 1 {
		t.Fatalf("unkeyed repeated upsert stored %d rows; want one", got)
	}
	if got := count(t, ctx, pool, `select count(*) from delivery_changes where repo=$1 and ref='8105' and kind='pull_request'`, pr.Repo); got != 1 {
		t.Fatalf("unkeyed repeated upsert logged %d changes; want one", got)
	}
	keyed := withDeliveryID(ctx, "relationship-upsert")
	pr.Title = "second"
	if err := UpsertPullRequest(keyed, pool, pr); err != nil {
		t.Fatal(err)
	}
	pr.Title = "replayed"
	if err := UpsertPullRequest(keyed, pool, pr); err != nil {
		t.Fatal(err)
	}
	var title string
	if err := pool.QueryRow(ctx, `select title from delivery_pull_requests where repo=$1 and number=$2`, pr.Repo, pr.Number).Scan(&title); err != nil || title != "second" {
		t.Fatalf("replayed delivery title = %q, %v; want second", title, err)
	}
	if got := appliedEffects(t, ctx, pool, "relationship-upsert"); got[effectPullRequest] != 1 || len(got) != 1 {
		t.Fatalf("replayed effects = %v; want one pull_request claim", got)
	}
}
