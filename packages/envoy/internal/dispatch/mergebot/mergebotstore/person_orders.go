package mergebotstore

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func (s *Store) PersonOrderCandidates(ctx context.Context) ([]mergebot.PersonOrderCandidate, error) {
	rows, err := s.pool.Query(ctx, `
		select a.id::text, a.issue_key, a.question, a.options, a.answer, e.actor, coalesce(e.id, 0)
		from asks a
		left join lateral (
			select e.id, e.actor from events e
			where e.type = 'ask.answered' and e.payload->>'id' = a.id::text
			  and coalesce(e.payload->>'restored', 'false') <> 'true'
			  and case when jsonb_typeof(e.payload->'answer') = 'object'
			                 and jsonb_typeof(a.answer) = 'object'
			           then ((e.payload->'answer') - 'id'::text) = (a.answer - 'id'::text)
			           else false end
			order by e.id asc limit 1
		) e on true
		where a.kind = 'question' and a.state = 'answered'
		  and a.question like 'Merge bot order: %'
		order by a.id`)
	if err != nil {
		return nil, fmt.Errorf("read person order asks: %w", err)
	}
	defer rows.Close()
	var candidates []mergebot.PersonOrderCandidate
	for rows.Next() {
		var candidate mergebot.PersonOrderCandidate
		var options, answer, actor []byte
		candidate.Ask.Kind, candidate.Ask.State = "question", "answered"
		if err := rows.Scan(&candidate.Ask.ID, &candidate.Ask.IssueKey, &candidate.Ask.Question, &options, &answer, &actor, &candidate.AnswerEventID); err != nil {
			return nil, fmt.Errorf("scan person order ask: %w", err)
		}
		for _, field := range []struct {
			name  string
			data  []byte
			value any
		}{
			{"options", options, &candidate.Ask.Options},
			{"answer", answer, &candidate.Ask.Answer},
		} {
			if err := json.Unmarshal(field.data, field.value); err != nil {
				candidate.ReadError = fmt.Sprintf("%s: %v", field.name, err)
			}
		}
		if len(actor) != 0 {
			if err := json.Unmarshal(actor, &candidate.AnswerActor); err != nil {
				candidate.ReadError = fmt.Sprintf("answer actor: %v", err)
			}
		}
		candidates = append(candidates, candidate)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read person order asks: %w", err)
	}
	return candidates, nil
}

// RecordPersonOrder keeps one row per answer. Followed stays true once the bot followed the
// order, so a later read that ends it (a merged pull request, an uncovered head) adds its reason
// without erasing that the order was followed.
func (s *Store) RecordPersonOrder(ctx context.Context, entry mergebot.PersonOrderJournal) error {
	_, err := s.pool.Exec(ctx, `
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
	if err != nil {
		return fmt.Errorf("record person order: %w", err)
	}
	return nil
}
