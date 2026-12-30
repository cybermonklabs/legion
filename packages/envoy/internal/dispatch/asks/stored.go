package asks

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// InBlocksUnchecked reads the asks that blocks of a document ask, each under its block: those of
// the blocks named, or of all where blocks is nil.
func InBlocksUnchecked(ctx context.Context, q store.Queryer, artifactID string, blocks []string) (map[string]Ask, error) {
	ofItsOwner := ""
	if _, atCut := asof.CutFrom(ctx); atCut {
		ofItsOwner = ` and (a.issue_key = (select d.issue_key from artifacts d where d.id = $1) or a.artifact_id = $1)`
	}
	found, err := q.Query(ctx, `
		select `+Columns+`
		from asks a
		where a.block_artifact_id = $1 and a.block_id is not null and ($2::text[] is null or a.block_id = any($2))`+ofItsOwner+`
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

// OpenRequestUnchecked reads the open approval request that names one of the documents, or nil: the newest
// of several.
func OpenRequestUnchecked(ctx context.Context, q store.Queryer, artifactIDs ...string) (*Ask, error) {
	ask, err := Scan(q.QueryRow(ctx, `select `+Columns+` from asks a where `+openRequestOf+`
		order by a.created_at desc, a.id desc limit 1`, artifactIDs))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the open approval request of document %s: %w", strings.Join(artifactIDs, ", "), err)
	}
	return &ask, nil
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

// QueueEndings queues the read of the asks with the ids that viewer may read, each with its state and
// answer as the graph holds them, and hands each to take. who is the reader whose view the scope
// follows. An ask that viewer may not read is not handed on.
func QueueEndings(b *pgx.Batch, ids []string, who model.Actor, viewer model.Viewer, take func(Ended)) {
	b.Queue(endingsStatement(), ids, refs.VisibilityArg(who), access.VisibilityArgument(viewer)).Query(func(found pgx.Rows) error {
		var held []byte
		var scope *string
		for found.Next() {
			ask, err := Scan(found, &held, &scope)
			if err != nil {
				return fmt.Errorf("read how asks ended: %w", err)
			}
			node, err := readNodeAnswer(held)
			if err != nil {
				return fmt.Errorf("read how ask %s ended: %w", ask.ID, err)
			}
			node.ApplyTo(&ask)
			take(Ended{Ask: ask, Scope: model.ScopeNamed(scope)})
		}
		if err := found.Err(); err != nil {
			return fmt.Errorf("read how asks ended: %w", err)
		}
		return nil
	})
}

var endingsStatement = sync.OnceValue(func() string {
	return `
		select ` + Columns + `, ` + rows.NodeAnswerColumn(`a`) + `, ` + readerScope(`$2`) + `
		from asks a where a.id = any($1::uuid[])
		  and ` + access.ItemOwnerClause(`a.issue_key`, `coalesce(a.artifact_id, a.block_artifact_id)`, `$3`)
})

// NodeAnswerColumnIn is rows.NodeAnswerColumnIn.
func NodeAnswerColumnIn(table, ask string) string { return rows.NodeAnswerColumnIn(table, ask) }
