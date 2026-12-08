package api

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
)

// text_rewrites.go reads the `rewrite` every read of an ask carries (model.TextRewrite). It is
// read beside the rest of what a read attaches, never by a write, never into an event payload,
// and never at a cut (queueAskReadDetails, attachAskReadFields):
//
//   - A rewritten ask's comes from its newest ask.edited, where that edit is a rewrite; an edit
//     after the rewrite that is no rewrite of its own leaves the wording the agent's again, and
//     the ask carries no rewrite.
//   - A person's Rewrite that runs, or failed after the wording was last written, reads from
//     ask_rewrites: rewriting while its run is younger than askRewriteBound, failed after.

// askRewriteBound is how long a person's Rewrite may run before a read takes it for one that
// stopped, and a new request replaces it: the side question's wait, twice a model call's bound
// (reviewer.DefaultTimeout, its wait for the pacer included) and a minute more. It reads
// sideQuestionWait when it is called, so a test that shortens the wait shortens the bound too.
func askRewriteBound() time.Duration {
	return sideQuestionWait + 2*reviewer.DefaultTimeout + time.Minute
}

// askRewriteStopped is the reason a run a stopped process left reads with.
const askRewriteStopped = "the rewrite did not finish"

// askRewritesStatement reads, $1 the ask ids and $2 askRewriteBound, each ask's newest ask.edited
// and its ask_rewrites row, for the asks that have a rewrite's edit or a row. The edits are read
// by ask id in a materialized step of their own, as the other present ask reads do: its type and
// its payload->>'id' are the predicate and the key of the partial index events_ask_payload_id, so
// the read seeks that index by ask id rather than scanning events in id order for each ask.
const askRewritesStatement = `
	with edits as materialized (
		select e.id, e.created_at, e.payload
		from events e
		where e.type = 'ask.edited' and e.payload->>'id' = any($1::uuid[]::text[])
	),
	newest as (
		select distinct on (payload->>'id') payload->>'id' as ask_id, created_at, payload
		from edits
		order by payload->>'id', id desc
	)
	select k.id::text, e.created_at, e.payload->'previous', e.payload->'rewrite',
		r.state, r.started_at, r.finished_at, r.original, coalesce(r.reason, ''),
		coalesce(r.state = 'rewriting' and r.started_at > now() - $2::interval, false)
	from unnest($1::uuid[]) as k(id)
	left join newest e on e.ask_id = k.id::text
	left join ask_rewrites r on r.ask_id = k.id
	where e.payload ? 'rewrite' or r.ask_id is not null`

// queueAskRewrites queues the read of the asks' rewrites in b, into into by ask id.
func queueAskRewrites(b *pgx.Batch, askIDs []string, into map[string]model.TextRewrite) {
	if len(askIDs) == 0 {
		return
	}
	bound := askRewriteBound()
	b.Queue(askRewritesStatement, askIDs, intervalOf(bound)).Query(func(rows pgx.Rows) error {
		return scanAskRewrites(rows, bound, into)
	})
}

// attachAskRewrites reads the asks' rewrites in one query on q (readAskRewrites) and stamps each
// ask with its own.
func attachAskRewrites(ctx context.Context, q queryer, asks []*model.Ask) error {
	rewrites, err := readAskRewrites(ctx, q, distinctAskIDs(asks))
	if err != nil {
		return err
	}
	applyAskRewrites(asks, rewrites)
	return nil
}

// readAskRewrites reads the rewrites of the asks ids names in one query on q, by ask id: an ask
// that carries none has no entry, and no ids cost no query. A Define of one ask reads its own
// rewrite so (the server's defineSubject), with no ask read to stamp.
func readAskRewrites(ctx context.Context, q queryer, ids []string) (map[string]model.TextRewrite, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	bound := askRewriteBound()
	rows, err := q.Query(ctx, askRewritesStatement, ids, intervalOf(bound))
	if err != nil {
		return nil, err
	}
	rewrites := map[string]model.TextRewrite{}
	if err := scanAskRewrites(rows, bound, rewrites); err != nil {
		return nil, err
	}
	return rewrites, nil
}

// applyAskRewrites stamps each ask with its rewrite, where it has one.
func applyAskRewrites(asks []*model.Ask, rewrites map[string]model.TextRewrite) {
	for _, ask := range asks {
		if rewrite, held := rewrites[ask.ID]; held {
			ask.Rewrite = &rewrite
		}
	}
}

// scanAskRewrites reads askRewritesStatement's rows, whose bound was bound, into into by ask id.
func scanAskRewrites(rows pgx.Rows, bound time.Duration, into map[string]model.TextRewrite) error {
	defer rows.Close()
	for rows.Next() {
		var row askRewriteRow
		if err := rows.Scan(&row.id, &row.editedAt, &row.previous, &row.rewrite, &row.state, &row.startedAt,
			&row.finishedAt, &row.runOriginal, &row.reason, &row.fresh); err != nil {
			return err
		}
		rewrite, err := row.textRewrite(bound)
		if err != nil {
			return err
		}
		if rewrite != nil {
			into[row.id] = *rewrite
		}
	}
	return rows.Err()
}

// askRewriteRow is one row of askRewritesStatement.
type askRewriteRow struct {
	id                    string
	editedAt              *time.Time
	previous, rewrite     []byte
	state                 *string
	startedAt, finishedAt *time.Time
	runOriginal           []byte
	reason                string
	fresh                 bool
}

// textRewrite is the ask's rewrite as its two sources give it, nil for none: its newest
// ask.edited, where that edit is a rewrite, and its ask_rewrites row, whose run is taken for one
// that stopped once it is older than bound.
func (row askRewriteRow) textRewrite(bound time.Duration) (*model.TextRewrite, error) {
	var (
		rewritten *model.TextRewrite
		// wordingAt is when an edit last wrote the ask's wording, zero where none did.
		wordingAt time.Time
	)
	if row.editedAt != nil {
		wordingAt = *row.editedAt
		if len(row.rewrite) > 0 && string(row.rewrite) != "null" {
			var (
				record   model.AskRewriteEdit
				previous model.AskEditPrevious
			)
			if err := json.Unmarshal(row.rewrite, &record); err != nil {
				return nil, fmt.Errorf("read the rewrite of ask %s: %w", row.id, err)
			}
			if err := json.Unmarshal(row.previous, &previous); err != nil {
				return nil, fmt.Errorf("read the original of ask %s: %w", row.id, err)
			}
			rewritten = &model.TextRewrite{
				State: model.RewriteRewritten, By: record.By, At: row.editedAt.UTC(), Reason: record.Reason,
				Original: model.TextWording{Body: previous.Question, Options: previous.Options, Multiple: previous.Multiple},
			}
		}
	}
	if row.state == nil || row.startedAt == nil {
		return rewritten, nil
	}
	run := model.TextRewrite{By: model.RewriteByPerson}
	if err := json.Unmarshal(row.runOriginal, &run.Original); err != nil {
		return nil, fmt.Errorf("read the original of ask %s's rewrite: %w", row.id, err)
	}
	switch {
	case *row.state == model.RewriteRewriting && row.fresh:
		run.State, run.At = model.RewriteRewriting, row.startedAt.UTC()
		return &run, nil
	case *row.state == model.RewriteRewriting && row.startedAt.After(wordingAt):
		run.State, run.At, run.Reason = model.RewriteFailed, row.startedAt.Add(bound).UTC(), askRewriteStopped
		return &run, nil
	case *row.state == model.RewriteFailed && row.finishedAt != nil && row.finishedAt.After(wordingAt):
		run.State, run.At, run.Reason = model.RewriteFailed, row.finishedAt.UTC(), row.reason
		return &run, nil
	}
	return rewritten, nil
}
