package store

import (
	"context"
	"strings"
	"testing"
)

// deliveryPullRequestsHeadRepoVersion is the migration that adds
// delivery_pull_requests.attribution_head_repo: the repository a stored pull request's head
// branch lives in, beside its attribution inputs.
const deliveryPullRequestsHeadRepoVersion = 20261215043907

// TestEveryStoredPullRequestReadsNoHeadRepository: a row stored before the migration keeps every
// fact it held and reads a null head repository after it, which no read of GitHub stored, and the
// column is nullable text with no default, so a row the release before inserts afterwards, whose
// insert names no such column, reads null too.
func TestEveryStoredPullRequestReadsNoHeadRepository(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, deliveryPullRequestsHeadRepoVersion-1)
	if _, err := store.Pool.Exec(ctx, `
		insert into delivery_pull_requests (repo, number, title, url, author, merged_at, attribution_title_keys,
			attribution_cited_issues, attribution_branch_keys, attribution_commit_keys)
		values ('acme/widgets', 1, 'feat: one', 'https://github.com/acme/widgets/pull/1', 'octocat', now(),
			'{}', '{}', '{}', '{}');
	`); err != nil {
		t.Fatalf("store a pull request before the migration: %v", err)
	}
	if err := store.migrate(ctx, migrationsThrough(t, deliveryPullRequestsHeadRepoVersion)); err != nil {
		t.Fatalf("migrate to %d: %v", deliveryPullRequestsHeadRepoVersion, err)
	}
	if _, err := store.Pool.Exec(ctx, `
		insert into delivery_pull_requests (repo, number, title, url, author, merged_at)
		values ('acme/widgets', 2, 'feat: two', 'https://github.com/acme/widgets/pull/2', 'octocat', now());
	`); err != nil {
		t.Fatalf("store a pull request as the release before stores one: %v", err)
	}
	for _, number := range []int{1, 2} {
		var title string
		var headRepo *string
		if err := store.Pool.QueryRow(ctx, `
			select title, attribution_head_repo from delivery_pull_requests where repo = 'acme/widgets' and number = $1
		`, number).Scan(&title, &headRepo); err != nil {
			t.Fatalf("read #%d: %v", number, err)
		}
		if headRepo != nil || title == "" {
			t.Errorf("#%d after the migration: title %q, head repository set %v; want its title kept and no head repository", number, title, headRepo != nil)
		}
	}

	// column_default is null for a column with no default, read here as the empty string.
	var dataType, isNullable, columnDefault string
	if err := store.Pool.QueryRow(ctx, `
		select data_type, is_nullable, coalesce(column_default, '')
		from information_schema.columns
		where table_schema = 'public' and table_name = 'delivery_pull_requests' and column_name = 'attribution_head_repo'
	`).Scan(&dataType, &isNullable, &columnDefault); err != nil {
		t.Fatalf("read information_schema.columns for delivery_pull_requests.attribution_head_repo: %v", err)
	}
	if dataType != "text" || isNullable != "YES" || columnDefault != "" {
		t.Fatalf("delivery_pull_requests.attribution_head_repo = (type %q, nullable %q, default %q), want (text, YES, no default)",
			dataType, isNullable, columnDefault)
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
