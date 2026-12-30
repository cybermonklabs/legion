package api

import (
	"context"

	"fmt"

	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var askEditsAndRewriteStatement = `
	with edits as materialized (
		select e.id, e.created_at, e.payload
		from events e
		where e.type = 'ask.edited' and e.payload->>'id' = $1::text
	)
	select e.payload->'previous', e.payload->'edited_by', e.created_at, e.payload->'rewrite',
		r.state, r.started_at, r.finished_at, r.heartbeat_at, r.original, coalesce(r.reason, ''), coalesce(r.instructions, ''),
		coalesce(r.state = 'rewriting' and not ` + core.StoppedRun("r", core.AskRewriteBound()) + `, false)
	from (select $1::text::uuid as id) k
	left join edits e on true
	left join ask_rewrites r on r.ask_id = k.id
	order by e.id`

func queueAskEditsAndRewrite(ctx context.Context, b *pgx.Batch, askID string, edits *[]model.AskEdit, rewrite **model.TextRewrite) {
	if _, atCut := asof.CutFrom(ctx); atCut {
		ids := []string{askID}
		b.Queue(inboxsql.AskEdits(ctx), ids).Query(func(rows pgx.Rows) error {
			byAsk, err := core.ScanListedAskEdits(rows, ids)
			*edits = byAsk[askID]
			return err
		})
		return
	}
	bound := core.AskRewriteBound()
	b.Queue(askEditsAndRewriteStatement, askID).Query(func(rows pgx.Rows) error {
		var err error
		*edits, *rewrite, err = scanAskEditsAndRewrite(rows, askID, bound)
		return err
	})
}

func scanAskEditsAndRewrite(rows pgx.Rows, askID string, bound time.Duration) ([]model.AskEdit, *model.TextRewrite, error) {
	edits := []model.AskEdit{}
	var rewrite *model.TextRewrite
	for rows.Next() {
		row := core.AskRewriteRow{Id: askID}
		var editedBy []byte
		if err := rows.Scan(&row.Previous, &editedBy, &row.EditedAt, &row.Rewrite, &row.State, &row.StartedAt,
			&row.FinishedAt, &row.HeartbeatAt, &row.RunOriginal, &row.Reason, &row.Instructions, &row.Running); err != nil {
			return nil, nil, fmt.Errorf("scan ask edit: %w", err)
		}
		if row.EditedAt != nil {
			edit, err := core.AskEditOf(row.Previous, editedBy, *row.EditedAt)
			if err != nil {
				return nil, nil, err
			}
			edits = append(edits, edit)
		}
		var err error
		if rewrite, err = row.TextRewrite(bound); err != nil {
			return nil, nil, err
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("load ask edits: %w", err)
	}
	return edits, rewrite, nil
}

func readAskRewrites(ctx context.Context, q core.Queryer, ids []string) (map[string]model.TextRewrite, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	bound := core.AskRewriteBound()
	rows, err := q.Query(ctx, inboxsql.AskRewrites, ids, core.IntervalOf(bound))
	if err != nil {
		return nil, err
	}
	rewrites := map[string]model.TextRewrite{}
	if err := core.ScanAskRewrites(rows, bound, rewrites); err != nil {
		return nil, err
	}
	return rewrites, nil
}
