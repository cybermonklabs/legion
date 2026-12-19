package mergebotstore

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// RecordPersonOrder keeps one row per answer. Followed stays true once the bot followed the
// order, so a later read that ends it (a merged pull request, an uncovered head) adds its reason
// without erasing that the order was followed. Its upsert is a try (store.TryWrite), so an
// answer's row another transaction holds is waited for outside the transaction.
func (s *Store) RecordPersonOrder(ctx context.Context, entry mergebot.PersonOrderJournal) error {
	err := s.pool.RunHolding(ctx, pgx.TxOptions{}, nil, func(tx pgx.Tx) error {
		_, err := store.TryWrite(ctx, tx, `
		insert into merge_bot_person_order_journal
			(repo, ask_id, answer_event_id, number, ordered_head, choice, followed, reason, covered_head)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		on conflict (ask_id, answer_event_id) do update set
			repo = excluded.repo, number = excluded.number, ordered_head = excluded.ordered_head, choice = excluded.choice,
			followed = merge_bot_person_order_journal.followed or excluded.followed, reason = excluded.reason,
			covered_head = coalesce(nullif(excluded.covered_head, ''), merge_bot_person_order_journal.covered_head),
			observed_at = now()
		where (merge_bot_person_order_journal.repo, merge_bot_person_order_journal.number,
			merge_bot_person_order_journal.ordered_head, merge_bot_person_order_journal.choice,
			merge_bot_person_order_journal.followed, merge_bot_person_order_journal.reason,
			merge_bot_person_order_journal.covered_head)
			is distinct from (excluded.repo, excluded.number, excluded.ordered_head, excluded.choice,
			merge_bot_person_order_journal.followed or excluded.followed, excluded.reason,
			coalesce(nullif(excluded.covered_head, ''), merge_bot_person_order_journal.covered_head))`,
			entry.Repo, entry.AskID, entry.AnswerEventID, entry.Number, entry.OrderedHead, string(entry.Choice),
			entry.Followed, entry.Reason, entry.CoveredHead)
		return err
	})
	if err != nil {
		return fmt.Errorf("record person order: %w", err)
	}
	return nil
}
