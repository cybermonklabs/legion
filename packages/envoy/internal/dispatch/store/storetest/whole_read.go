package storetest

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/attributiontext"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ItemWords is what the words of a pull request name and cite, in the form in which its item stores them.
type ItemWords struct {
	TitleOnlyKeys, TitleKeys, CitedIssues, BranchKeys, CommitKeys, BodyTrailerKeys, CommitTrailerKeys []string
}

// StoreWholeRead stores on the item of a pull request what Dispatch's own read of all its words stores, and makes the item
// where none stands.
func StoreWholeRead(t testing.TB, pool *store.Pool, repo string, number int, words ItemWords) {
	t.Helper()
	for _, list := range []*[]string{&words.TitleOnlyKeys, &words.TitleKeys, &words.CitedIssues, &words.BranchKeys, &words.CommitKeys, &words.BodyTrailerKeys, &words.CommitTrailerKeys} {
		if *list == nil {
			*list = []string{}
		}
	}
	inputs, err := json.Marshal(words)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `select public.fill_pull_request_item_claims($1, $2)`, repo, number); err != nil {
		t.Fatalf("settle the item of %s#%d: %v", repo, number, err)
	}
	if _, err := pool.Exec(t.Context(), `
		update public.pull_request_items i
		set own_inputs = jsonb_build_object('version', $3::integer, 'head_sha', h.head_sha, 'base_ref', h.base_ref, 'head_ref', h.head_ref,
				'title', h.title, 'read_inputs_digest', h.read_inputs_digest, 'url', 'https://github.com/' || $1::text || '/pull/' || $2::integer, 'inputs', $4::jsonb),
			own_issue_keys = '{}', own_cited_issues = '{}', own_claims_unread = false, own_words_unread = false
		from (values (1)) item left join public.pull_request_heads h on lower(h.repo) = lower($1) and h.number = $2
		where i.repo = regexp_replace(lower($1), '\.git$', '') and i.number = $2`, repo, number, attributiontext.Version, inputs); err != nil {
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
