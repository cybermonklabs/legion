package store

import (
	"context"
	"encoding/json"
	"maps"
	"strings"
	"testing"
)

// deliveryPullRequestsHeadRepoVersion is the migration that adds
// delivery_pull_requests.attribution_head_repo: the repository a stored pull request's head
// branch lives in, beside its attribution inputs.
const deliveryPullRequestsHeadRepoVersion = 20261215043907

// TestEveryStoredPullRequestReadsNoHeadRepository: a row stored before the migration reads, after
// it, every column it held with the value it held, and a null head repository, which no read of
// GitHub stored; and a row the release before inserts afterwards, whose insert names no such
// column, reads null there too. It reads row 1 whole before and after the migration and row 2
// after it, and checks that the backfill's index takes a row with no head repository.
func TestEveryStoredPullRequestReadsNoHeadRepository(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, deliveryPullRequestsHeadRepoVersion-1)
	if _, err := store.Pool.Exec(ctx, `
		insert into delivery_pull_requests (repo, number, title, url, author, merged_at, issue_key, sessions,
			attribution_title_keys, attribution_cited_issues, attribution_branch_keys, attribution_commit_keys,
			attribution_body_trailer_keys, attribution_commit_trailer_keys, attribution_checked_at)
		values ('acme/widgets', 1, 'feat: one', 'https://github.com/acme/widgets/pull/1', 'octocat', now(), null,
			'{ses-1}', '{ATTR-1}', '{https://github.com/acme/widgets/issues/9}', '{ATTR-2}', '{}', '{}', '{ATTR-3}', now());
	`); err != nil {
		t.Fatalf("store a pull request before the migration: %v", err)
	}
	row := func(number int) map[string]any {
		t.Helper()
		var raw []byte
		if err := store.Pool.QueryRow(ctx, `
			select to_jsonb(d) from delivery_pull_requests d where repo = 'acme/widgets' and number = $1
		`, number).Scan(&raw); err != nil {
			t.Fatalf("read #%d: %v", number, err)
		}
		var columns map[string]any
		if err := json.Unmarshal(raw, &columns); err != nil {
			t.Fatalf("decode #%d: %v", number, err)
		}
		return columns
	}
	before := row(1)
	if err := store.migrate(ctx, migrationsThrough(t, deliveryPullRequestsHeadRepoVersion)); err != nil {
		t.Fatalf("migrate to %d: %v", deliveryPullRequestsHeadRepoVersion, err)
	}
	after := row(1)
	added := map[string]any{}
	for _, column := range []string{"attribution_head_repo", "attribution_gone_since", "attribution_retry_after"} {
		value, found := after[column]
		if !found || value != nil {
			t.Fatalf("#1 after the migration holds %s %v (column read %v), want null", column, value, found)
		}
		added[column] = value
		delete(after, column)
	}
	if !maps.EqualFunc(before, after, func(a, b any) bool {
		left, _ := json.Marshal(a)
		right, _ := json.Marshal(b)
		return string(left) == string(right)
	}) {
		t.Fatalf("#1 after the migration = %v with the new columns %v, want every column it held before, %v", after, added, before)
	}

	if _, err := store.Pool.Exec(ctx, `
		insert into delivery_pull_requests (repo, number, title, url, author, merged_at)
		values ('acme/widgets', 2, 'feat: two', 'https://github.com/acme/widgets/pull/2', 'octocat', now());
	`); err != nil {
		t.Fatalf("store a pull request as the release before stores one: %v", err)
	}
	if headRepo, added := row(2)["attribution_head_repo"]; !added || headRepo != nil {
		t.Fatalf("#2, stored as the release before stores one, holds head repository %v (column read %v), want null", headRepo, added)
	}

	// The backfill's index follows its condition, which now takes a row with no head repository,
	// so the backfill's read of the rows stored before the migration stays an index scan.
	var definition string
	if err := store.Pool.QueryRow(ctx, `select pg_get_indexdef('delivery_pull_requests_attribution_unread'::regclass)`).Scan(&definition); err != nil {
		t.Fatalf("read the definition of delivery_pull_requests_attribution_unread: %v", err)
	}
	if !strings.Contains(definition, "attribution_head_repo IS NULL") {
		t.Fatalf("delivery_pull_requests_attribution_unread = %s, want its predicate to take a row with no head repository", definition)
	}
}
