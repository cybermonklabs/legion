package storetest

import (
	"testing"

	"github.com/sjawhar/envoy/attributiontext"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// StoreWholeRead stores on the items of repo's pull requests what Dispatch's own read of their words stores, taken from
// their delivery rows. A delivery row alone is no proof that every commit was read.
func StoreWholeRead(t testing.TB, pool *store.Pool, repo string, numbers ...int) {
	t.Helper()
	for _, number := range numbers {
		if _, err := pool.Exec(t.Context(), `select public.settle_pull_request_item_claim_marks(regexp_replace(lower($1), '\.git$', ''), $2)`, repo, number); err != nil {
			t.Fatalf("settle the item of %s#%d: %v", repo, number, err)
		}
		if _, err := pool.Exec(t.Context(), `
			update public.pull_request_items i
			set own_inputs = jsonb_build_object('version', $3::integer, 'head_sha', h.head_sha, 'base_ref', h.base_ref, 'head_ref', h.head_ref,
				'title', h.title, 'read_inputs_digest', h.read_inputs_digest, 'url', d.url, 'inputs', jsonb_build_object(
					'TitleKeys', d.attribution_title_keys, 'CitedIssues', d.attribution_cited_issues, 'BranchKeys', d.attribution_branch_keys,
					'CommitKeys', d.attribution_commit_keys, 'BodyTrailerKeys', d.attribution_body_trailer_keys,
					'CommitTrailerKeys', d.attribution_commit_trailer_keys, 'TitleOnlyKeys', d.attribution_title_only_keys,
					'HeadRepo', d.attribution_head_repo)),
				own_claims_unread = false, own_words_unread = false
			from public.delivery_pull_requests d
			left join public.pull_request_heads h on lower(h.repo) = lower(d.repo) and h.number = d.number
			where i.repo = regexp_replace(lower($1), '\.git$', '') and i.number = $2 and lower(d.repo) = lower($1) and d.number = $2`,
			repo, number, attributiontext.Version); err != nil {
			t.Fatalf("store the words of %s#%d: %v", repo, number, err)
		}
		if _, err := pool.Exec(t.Context(), `select public.refresh_pull_request_item_claims(regexp_replace(lower($1), '\.git$', ''), $2)`, repo, number); err != nil {
			t.Fatalf("refresh the claims of %s#%d: %v", repo, number, err)
		}
		var unread bool
		if err := pool.QueryRow(t.Context(), `select item_words_unread from public.pull_request_items
			where repo = regexp_replace(lower($1), '\.git$', '') and number = $2`, repo, number).Scan(&unread); err != nil || unread {
			t.Fatalf("the words of %s#%d are still unread: %t, %v", repo, number, unread, err)
		}
	}
}
