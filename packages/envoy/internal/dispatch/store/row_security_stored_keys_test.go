package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

const apartFromItemSQL = `
	with named (source, repo, number, head_sha, head_ref, read_via) as (
		select 'pull_request_heads', regexp_replace(lower(h.repo), '\.git$', ''), h.number, lower(h.head_sha), coalesce(h.head_ref, ''), regexp_replace(lower(coalesce(h.read_via, '')), '\.git$', '')
		from pull_request_heads h where h.head_sha <> ''
		union all
		select 'pull_request_former_heads', regexp_replace(lower(f.repo), '\.git$', ''), f.number, lower(f.head_sha), null, null from pull_request_former_heads f where f.head_sha <> ''
	), apart as (
		select format('the item of %s#%s holds no commit %s, which %s names', n.repo, n.number, n.head_sha, n.source) as said, n.repo, n.number from named n
		where n.repo <> '' and n.number > 0 and not exists (select from pull_request_item_heads i where i.repo = n.repo and i.number = n.number and i.head_sha = n.head_sha
			and i.head_ref = coalesce(n.head_ref, i.head_ref) and i.read_via = coalesce(n.read_via, i.read_via))
		union all
		select format('the item of %s#%s holds the claims %s, and its sources give %s', i.repo, i.number, held.claims, given.claims), i.repo, i.number from pull_request_items i
		cross join lateral pull_request_item_claims(i.repo, i.number) c
		cross join lateral (select concat_ws(' ', i.item_claim_issue_keys, i.item_claims_unread, i.item_own_claimed, i.item_words_unread) as claims) held
		cross join lateral (select concat_ws(' ', c.issue_keys, c.unread, c.own_claimed, c.words_unread) as claims) given
		where held.claims <> given.claims
	)
	select said from apart where not exists (select from pull_request_item_claim_marks m where m.repo = apart.repo and m.number = apart.number) order by said limit 5`

// itemsApartFromTheirSources describes at most five commits and claims that no item holds and that no mark owes it.
func (s *Store) itemsApartFromTheirSources(ctx context.Context) ([]string, error) {
	rows, err := s.Pool.Query(ctx, apartFromItemSQL)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
