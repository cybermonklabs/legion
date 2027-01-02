package store

import (
	"context"
	"testing"
)

func TestTheReviewSeenFillMarksOnlyTheStoredDecisionsThatShowAReview(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const fill, version = "20270101194134_pull_request_window_review_seen_fill", 20270101194134
	db := openEmptyTestStore(t)
	if _, err := db.MigrateLoaded(ctx, EmbeddedMigrations, func(v int) bool { return v != version }); err != nil {
		t.Fatalf("migrate without %s: %v", fill, err)
	}
	if _, err := db.Pool.Exec(ctx, `
		insert into pull_request_window_facts (repo, number, head_sha, review_decision, github_readiness) values
			('acme/widgets', 1, 'h1', 'APPROVED', null),
			('acme/widgets', 2, 'h2', 'CHANGES_REQUESTED', null),
			('acme/widgets', 3, 'h3', 'REVIEW_REQUIRED', null),
			('acme/widgets', 4, 'h4', 'NONE', null),
			('acme/widgets', 5, 'h5', null, null),
			('acme/widgets', 6, 'h6', 'REVIEW_REQUIRED', '{"review": "APPROVED"}'),
			('acme/widgets', 7, 'h7', null, '{"review": "CHANGES_REQUESTED"}'),
			('acme/widgets', 8, 'h8', null, '{"review": "REVIEW_REQUIRED"}')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, readMigrationText(t, fill+".up.sql")); err != nil {
		t.Fatalf("run %s: %v", fill, err)
	}
	want := map[int]bool{1: true, 2: true, 3: false, 4: false, 5: false, 6: true, 7: true, 8: false}
	rows, err := db.Pool.Query(ctx, `select number, review_seen from pull_request_window_facts where repo = 'acme/widgets'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	got := map[int]bool{}
	for rows.Next() {
		var number int
		var seen bool
		if err := rows.Scan(&number, &seen); err != nil {
			t.Fatal(err)
		}
		got[number] = seen
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(got) != len(want) {
		t.Fatalf("read %d rows, want %d: %v", len(got), len(want), got)
	}
	for number, seen := range want {
		if got[number] != seen {
			t.Errorf("#%d review_seen = %t after the fill, want %t", number, got[number], seen)
		}
	}
}
