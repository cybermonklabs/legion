package docs

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func documentIndexOwed(ctx context.Context, tx pgx.Tx, id string, rule int) (bool, error) {
	var owed bool
	err := tx.QueryRow(ctx, `select b.version is null or `+refs.OwedMarkListed("b", "$2::integer")+` from document_block_versions b where b.artifact_id=$1`, id, rule).Scan(&owed)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read whether document %s owes its block index: %w", id, err)
	}
	return owed, nil
}

func (s *Service) countOwedIndex(ctx context.Context, id string) {
	if write := joinedLiveWrite(ctx, id); write != nil {
		if write.owedIndex {
			return
		}
		write.owedIndex = true
		if write.scope != nil {
			write.scope.countWhole(indexWholeSite, wholeCauseOwedIndex)
		}
		return
	}
	s.blockWork().wholeDocument(indexWholeSite, wholeCauseOwedIndex)
}

func (s *Service) prepareOwedIndex(ctx context.Context, tx pgx.Tx, id string, rendered renderedTree) (renderedTree, bool, error) {
	owed, err := documentIndexOwed(ctx, tx, id, s.markingRule)
	if err != nil {
		return rendered, false, err
	}
	if write := joinedLiveWrite(ctx, id); write != nil {
		owed = owed || write.owedIndex
	}
	if !owed {
		return rendered, false, nil
	}
	if joinedLiveWrite(ctx, id) != nil {
		s.countOwedIndex(ctx, id)
	}
	if rendered.tree == nil && rendered.document == nil {
		return rendered, true, nil
	}
	schema := pmdoc.ServedSchema()
	if rendered.layout != nil && rendered.schema == schema && rendered.layout.Schema() == schema {
		if _, _, err := versionIndexSources(s.logger, id, rendered.markdown, rendered); err == nil {
			return rendered, true, nil
		}
	}
	tree, err := rendered.sparseDocument().Whole()
	if err != nil {
		return rendered, true, fmt.Errorf("%w: document %s's owed index needs its complete source rendering", ErrServiceUnavailable, id)
	}
	markdown, offsets, layout, err := documentRenderingWithLayout(tree)
	if err != nil {
		return rendered, true, err
	}
	if markdown != rendered.markdown {
		return rendered, true, fmt.Errorf("document %s's owed index tree does not render as its version", id)
	}
	rendered.offsets, rendered.layout, rendered.schema = offsets, layout, schema
	return rendered, true, nil
}
