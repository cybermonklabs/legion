package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

const apartFromItemSQL = `
	with apart as (
		select format('the item of %s#%s holds the claims %s, and its sources give %s', i.repo, i.number, held.claims, given.claims) as said, i.repo, i.number from pull_request_items i
		cross join lateral pull_request_item_claims(i.repo, i.number) c
		cross join lateral (select concat_ws(' ', i.item_claim_issue_keys, i.item_claims_unread, i.item_own_claimed, i.item_words_unread) as claims) held
		cross join lateral (select concat_ws(' ', c.issue_keys, c.unread, c.own_claimed, c.words_unread) as claims) given
		where held.claims <> given.claims
	)
	select said from apart where not exists (select from pull_request_item_claim_marks m where m.repo = apart.repo and m.number = apart.number) order by said limit 5`

// itemsApartFromTheirSources describes at most five items whose claims are not those of their sources and that no mark owes.
func (s *Store) itemsApartFromTheirSources(ctx context.Context) ([]string, error) {
	rows, err := s.Pool.Query(ctx, apartFromItemSQL)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
