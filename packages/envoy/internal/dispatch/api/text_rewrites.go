package api

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
)

func askRewriteBound() time.Duration {
	return 2*reviewer.DefaultTimeout + time.Minute
}

const askRewriteStopped = "the rewrite did not finish"

const (
	runHeartbeat      = 5 * time.Second
	runHeartbeatLapse = inboxsql.RewriteHeartbeatLapse
)

func stoppedRun(alias string, bound time.Duration) string {
	return inboxsql.StoppedRewrite(alias, "interval '"+intervalOf(bound)+"'")
}

func stoppedAt(startedAt time.Time, heartbeatAt *time.Time, bound time.Duration) time.Time {
	if heartbeatAt != nil && !heartbeatAt.Before(startedAt) {
		return heartbeatAt.Add(runHeartbeatLapse)
	}
	return startedAt.Add(bound)
}

func queueAskRewrites(b *pgx.Batch, askIDs []string, into map[string]model.TextRewrite) {
	if len(askIDs) == 0 {
		return
	}
	bound := askRewriteBound()
	b.Queue(inboxsql.AskRewrites, askIDs, intervalOf(bound)).Query(func(rows pgx.Rows) error {
		return scanAskRewrites(rows, bound, into)
	})
}

var askEditsAndRewriteStatement = `
	with edits as materialized (
		select e.id, e.created_at, e.payload
		from events e
		where e.type = 'ask.edited' and e.payload->>'id' = $1::text
	)
	select e.payload->'previous', e.payload->'edited_by', e.created_at, e.payload->'rewrite',
		r.state, r.started_at, r.finished_at, r.heartbeat_at, r.original, coalesce(r.reason, ''), coalesce(r.instructions, ''),
		coalesce(r.state = 'rewriting' and not ` + stoppedRun("r", askRewriteBound()) + `, false)
	from (select $1::text::uuid as id) k
	left join edits e on true
	left join ask_rewrites r on r.ask_id = k.id
	order by e.id`

func queueAskEditsAndRewrite(ctx context.Context, b *pgx.Batch, askID string, edits *[]model.AskEdit, rewrite **model.TextRewrite) {
	if _, atCut := asof.CutFrom(ctx); atCut {
		ids := []string{askID}
		b.Queue(inboxsql.AskEdits(ctx), ids).Query(func(rows pgx.Rows) error {
			byAsk, err := scanListedAskEdits(rows, ids)
			*edits = byAsk[askID]
			return err
		})
		return
	}
	bound := askRewriteBound()
	b.Queue(askEditsAndRewriteStatement, askID).Query(func(rows pgx.Rows) error {
		var err error
		*edits, *rewrite, err = scanAskEditsAndRewrite(rows, askID, bound)
		return err
	})
}

// scanAskEditsAndRewrite reads askEditsAndRewriteStatement's rows for the ask askID, judging its
// rewrite's run by bound (askRewriteRow.textRewrite).
func scanAskEditsAndRewrite(rows pgx.Rows, askID string, bound time.Duration) ([]model.AskEdit, *model.TextRewrite, error) {
	edits := []model.AskEdit{}
	var rewrite *model.TextRewrite
	for rows.Next() {
		row := askRewriteRow{id: askID}
		var editedBy []byte
		if err := rows.Scan(&row.previous, &editedBy, &row.editedAt, &row.rewrite, &row.state, &row.startedAt,
			&row.finishedAt, &row.heartbeatAt, &row.runOriginal, &row.reason, &row.instructions, &row.running); err != nil {
			return nil, nil, fmt.Errorf("scan ask edit: %w", err)
		}
		if row.editedAt != nil {
			edit, err := askEditOf(row.previous, editedBy, *row.editedAt)
			if err != nil {
				return nil, nil, err
			}
			edits = append(edits, edit)
		}
		var err error
		if rewrite, err = row.textRewrite(bound); err != nil {
			return nil, nil, err
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("load ask edits: %w", err)
	}
	return edits, rewrite, nil
}

func readAskRewrites(ctx context.Context, q queryer, ids []string) (map[string]model.TextRewrite, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	bound := askRewriteBound()
	rows, err := q.Query(ctx, inboxsql.AskRewrites, ids, intervalOf(bound))
	if err != nil {
		return nil, err
	}
	rewrites := map[string]model.TextRewrite{}
	if err := scanAskRewrites(rows, bound, rewrites); err != nil {
		return nil, err
	}
	return rewrites, nil
}

func applyAskRewrites(asks []*model.Ask, rewrites map[string]model.TextRewrite) {
	for _, ask := range asks {
		if rewrite, held := rewrites[ask.ID]; held {
			ask.Rewrite = &rewrite
		}
	}
}

func scanAskRewrites(rows pgx.Rows, bound time.Duration, into map[string]model.TextRewrite) error {
	defer rows.Close()
	for rows.Next() {
		if err := scanAskRewrite(rows, bound, into); err != nil {
			return err
		}
	}
	return rows.Err()
}

func scanAskRewrite(source pgx.Row, bound time.Duration, into map[string]model.TextRewrite) error {
	var row askRewriteRow
	if err := source.Scan(&row.id, &row.editedAt, &row.previous, &row.rewrite, &row.state, &row.startedAt,
		&row.finishedAt, &row.heartbeatAt, &row.runOriginal, &row.reason, &row.instructions, &row.running); err != nil {
		return err
	}
	rewrite, err := row.textRewrite(bound)
	if err != nil {
		return err
	}
	if rewrite != nil {
		into[row.id] = *rewrite
	}
	return nil
}

type askRewriteRow struct {
	id                                 string
	editedAt                           *time.Time
	previous, rewrite                  []byte
	state                              *string
	startedAt, finishedAt, heartbeatAt *time.Time
	runOriginal                        []byte
	reason, instructions               string
	running                            bool
}

func (row askRewriteRow) textRewrite(bound time.Duration) (*model.TextRewrite, error) {
	var (
		rewritten *model.TextRewrite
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
				State: model.RewriteRewritten, By: record.By, At: row.editedAt.UTC(), Instructions: record.Reason,
				Reason:   keptSentences(record.Kept),
				Original: model.TextWording{Body: previous.Question, Options: previous.Options, Multiple: previous.Multiple},
			}
			if record.Original != nil {
				rewritten.Original = *record.Original
			}
		}
	}
	if row.state == nil || row.startedAt == nil {
		return rewritten, nil
	}
	run := model.TextRewrite{By: model.RewriteByPerson, Instructions: row.instructions}
	if err := json.Unmarshal(row.runOriginal, &run.Original); err != nil {
		return nil, fmt.Errorf("read the original of ask %s's rewrite: %w", row.id, err)
	}
	switch {
	case *row.state == model.RewriteRewriting && row.running:
		run.State, run.At = model.RewriteRewriting, row.startedAt.UTC()
		return &run, nil
	case *row.state == model.RewriteRewriting && row.startedAt.After(wordingAt):
		run.State, run.At, run.Reason = model.RewriteFailed, stoppedAt(*row.startedAt, row.heartbeatAt, bound).UTC(), askRewriteStopped
		return &run, nil
	case *row.state == model.RewriteFailed && row.finishedAt != nil && row.finishedAt.After(wordingAt):
		run.State, run.At, run.Reason = model.RewriteFailed, row.finishedAt.UTC(), row.reason
		return &run, nil
	}
	return rewritten, nil
}

func keptSentences(kept []string) string {
	sentences := make([]string, 0, len(kept))
	for _, name := range kept {
		if sentence := reviewer.Keep(name).Sentence(); sentence != "" {
			sentences = append(sentences, sentence)
		}
	}
	return strings.Join(sentences, " ")
}
