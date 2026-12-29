package asks

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// InBlocksUnchecked reads the asks that blocks of a document ask, each under its block: those of
// the blocks named, or of all where blocks is nil.
func InBlocksUnchecked(ctx context.Context, q store.Queryer, artifactID string, blocks []string) (map[string]Ask, error) {
	source := asof.AsksOfDocuments(ctx, `asks`, `d.id = $1`, `(select d.issue_key from public.artifacts d where d.id = $1)`)
	found, err := q.Query(ctx, `
		select `+Columns+`
		from `+source+`
		where a.block_artifact_id = $1 and a.block_id is not null and ($2::text[] is null or a.block_id = any($2))
	`, artifactID, blocks)
	if err != nil {
		return nil, fmt.Errorf("read the asks of document %s: %w", artifactID, err)
	}
	read, err := pgx.CollectRows(found, func(row pgx.CollectableRow) (Ask, error) { return Scan(row) })
	if err != nil {
		return nil, fmt.Errorf("read the asks of document %s: %w", artifactID, err)
	}
	asks := make(map[string]Ask, len(read))
	for _, ask := range read {
		asks[*ask.BlockID] = ask
	}
	return asks, nil
}

// OpenRequestUnchecked reads the open approval request that names the document, or nil: the newest
// of several.
func OpenRequestUnchecked(ctx context.Context, q store.Queryer, artifactID string) (*Ask, error) {
	read, err := q.Query(ctx, `select `+Columns+` from asks a where `+openRequestOf, []string{artifactID})
	if err != nil {
		return nil, fmt.Errorf("read the open approval request of document %s: %w", artifactID, err)
	}
	open, err := pgx.CollectRows(read, func(row pgx.CollectableRow) (Ask, error) { return Scan(row) })
	if err != nil {
		return nil, fmt.Errorf("read the open approval request of document %s: %w", artifactID, err)
	}
	return newestRequest(open), nil
}

// NodeAnswersUnchecked reads what the nodes of the asks with the ids hold of their answers. An ask
// whose row names no node has none.
func NodeAnswersUnchecked(ctx context.Context, q store.Queryer, ids []string) (map[string]NodeAnswer, error) {
	found, err := q.Query(ctx, `select a.id::text, a.node_answer
		from `+rows.Judged(rows.ID, rows.NodeAnswer)+` a where a.id = any($1::uuid[]) and a.node_answer is not null`, ids)
	if err != nil {
		return nil, fmt.Errorf("read the answers of asks off their nodes: %w", err)
	}
	answers := make(map[string]NodeAnswer, len(ids))
	var id string
	var held []byte
	if _, err := pgx.ForEachRow(found, []any{&id, &held}, func() error {
		answer, err := readNodeAnswer(held)
		if err != nil {
			return fmt.Errorf("ask %s: %w", id, err)
		}
		answers[id] = answer
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the answers of asks off their nodes: %w", err)
	}
	return answers, nil
}

// EndedUnchecked reads the asks of a closed issue whose documents show how they ended: those that
// blocks ask and those with the ids withdrawn, in the order of their ids.
func (r *Reads) EndedUnchecked(ctx context.Context, issueKey string, withdrawn []string) ([]Ask, error) {
	found, err := r.db.Query(ctx, `select `+placedColumns+` `+placedFrom+`
		where a.issue_key = $1 and (a.id = any($2::uuid[]) or (a.state in ('resolved', 'answered') and a.block_id is not null))
		order by a.id`, issueKey, withdrawn)
	if err != nil {
		return nil, fmt.Errorf("read the issue's asks: %w", err)
	}
	ended, err := pgx.CollectRows(found, func(row pgx.CollectableRow) (Ask, error) { return scanPlaced(row) })
	if err != nil {
		return nil, fmt.Errorf("read the issue's asks: %w", err)
	}
	pointers := make([]*Ask, len(ended))
	for index := range ended {
		pointers[index] = &ended[index]
	}
	return ended, r.opened(ctx, pointers)
}

// Ended is an ask with the document that its text belongs to, as the reader sees it.
type Ended struct {
	Ask
	Scope model.TextScope
}

// EndingsUnchecked reads the asks with the ids, each with its state and answer as the graph holds them,
// for a reader who found them.
func EndingsUnchecked(ctx context.Context, q store.Queryer, who model.Actor, ids []string) ([]Ended, error) {
	found, err := q.Query(ctx, `
		select `+Columns+`, `+rows.NodeAnswerColumn(`a`)+`, `+readerScope(`$2`)+`
		from asks a where a.id = any($1::uuid[])`, ids, refs.VisibilityArg(who))
	if err != nil {
		return nil, fmt.Errorf("read how asks ended: %w", err)
	}
	ended, err := pgx.CollectRows(found, func(row pgx.CollectableRow) (Ended, error) {
		var held []byte
		var scope *string
		ask, err := Scan(row, &held, &scope)
		if err != nil {
			return Ended{}, err
		}
		node, err := readNodeAnswer(held)
		if err != nil {
			return Ended{}, fmt.Errorf("ask %s: %w", ask.ID, err)
		}
		node.ApplyTo(&ask)
		return Ended{Ask: ask, Scope: model.ScopeNamed(scope)}, nil
	})
	if err != nil {
		return nil, fmt.Errorf("read how asks ended: %w", err)
	}
	return ended, nil
}
