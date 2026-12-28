package delivery

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestANewIssueAndANewLinkSearchTheItemsByAnIndex stores issues and links on one connection while there is no item, so that it
// can keep a plan, and again beside many items that nobody has analyzed.
func TestANewIssueAndANewLinkSearchTheItemsByAnIndex(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	const before, items = 8, 5000
	for _, kept := range []bool{false, true} {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		exec := func(statement string, args ...any) {
			t.Helper()
			if _, err := tx.Exec(ctx, statement, args...); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}
		exec(`insert into projects (key, name, default_assignee) values ('FIND', 'Find', 'alice')`)
		if kept {
			exec(`alter function issues_item_claims() reset plan_cache_mode; alter function issue_external_links_item_claims() reset plan_cache_mode`)
		}
		saves := func(number int) {
			t.Helper()
			exec(`insert into issues (key, project_key, number, title, created_by, rank) values ('FIND-' || $1::integer, 'FIND', $1, 'Issue', '{"kind":"user","id":"alice"}', $1::text)`, number)
			exec(`insert into issue_external_links (issue_key, url, kind) values ('FIND-' || $1::integer, 'https://github.com/acme/cited/issues/' || $1::integer, 'url')`, number)
		}
		for number := range before {
			saves(number + 1)
		}
		exec(`insert into pull_request_items (repo, number, unfound_issue_keys, cited_addresses)
			select 'acme/found', n, array['FIND-' || n], array['https://github.com/acme/cited/issues/' || n] from generate_series(1, $1::integer) n`, items)
		if searched := itemsReadInOrder(t, tx, func() { saves(before + 1) }); (searched == 0) != !kept {
			t.Errorf("a new issue and a new link read %d items one after another, with a plan that the connection can keep: %t", searched, kept)
		}
		var marks int
		if err := tx.QueryRow(ctx, `select count(*) from pull_request_item_claim_marks where repo = 'acme/found' and number = $1`, before+1).Scan(&marks); err != nil {
			t.Fatal(err)
		}
		if marks != 2 {
			t.Errorf("the issue and the link left %d marks for the pull request that names both, want 2", marks)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
}

func itemsReadInOrder(t *testing.T, tx pgx.Tx, act func()) int {
	t.Helper()
	read := func() (rows int) {
		t.Helper()
		if err := tx.QueryRow(t.Context(), `select seq_tup_read from pg_stat_xact_all_tables where relid = 'public.pull_request_items'::regclass`).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	from := read()
	act()
	return read() - from
}
