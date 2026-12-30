package docs

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

// AnchorBlockBackfill counts the comments whose quote was given its block and those whose quote
// stands in no block, or in several.
type AnchorBlockBackfill struct {
	Comments int
	Skipped  int
}

// BackfillAnchorBlocks gives the anchor of each comment that names no block the block of its quote.
func (s *Service) BackfillAnchorBlocks(ctx context.Context) (AnchorBlockBackfill, error) {
	ctx = poolguard.WithTransactionTracking(ctx)
	candidates, err := s.anchorBlockCandidates(ctx)
	if err != nil {
		return AnchorBlockBackfill{}, err
	}
	var result AnchorBlockBackfill
	for _, id := range candidates {
		updated, skipped, err := s.backfillAnchorBlock(ctx, id)
		if err != nil {
			return AnchorBlockBackfill{}, err
		}
		if updated {
			result.Comments++
		}
		if skipped {
			result.Skipped++
		}
	}
	return result, nil
}

func (s *Service) anchorBlockCandidates(ctx context.Context) ([]string, error) {
	rows, err := s.store.Pool.Query(ctx, `
		select id::text
		from comments
		where anchor is not null and nullif(anchor->>'block_id', '') is null
		order by id
	`)
	if err != nil {
		return nil, fmt.Errorf("list comment anchor blocks: %w", err)
	}
	defer rows.Close()

	var candidates []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan comment anchor block: %w", err)
		}
		candidates = append(candidates, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate comment anchor blocks: %w", err)
	}
	return candidates, nil
}

func (s *Service) backfillAnchorBlock(ctx context.Context, id string) (updated, skipped bool, err error) {
	var found bool
	err = s.store.Pool.InBackground(ctx, store.BackgroundStep{
		Name: "anchor-block-backfill", Subject: id, Hold: -1, OutsidePlaces: true,
		Opening: func(ctx context.Context, tx pgx.Tx, _ int) (err error) {
			if found, err = refs.LockItemOwner(ctx, tx, refs.ItemComment, id); err != nil {
				return fmt.Errorf("lock the owner of comment anchor %s: %w", id, err)
			}
			return nil
		},
		Work: func(ctx context.Context, tx pgx.Tx) (err error) {
			if !found {
				return tx.Rollback(ctx)
			}
			updated, skipped, err = s.pinAnchorBlock(ctx, tx, id)
			return err
		},
	})
	if err != nil {
		return false, false, err
	}
	return updated, skipped, nil
}

func (s *Service) pinAnchorBlock(ctx context.Context, tx pgx.Tx, id string) (updated, skipped bool, err error) {
	var encoded []byte
	switch err := tx.QueryRow(ctx, `
		select anchor
		from comments
		where id = $1 and anchor is not null and nullif(anchor->>'block_id', '') is null
	`, id).Scan(&encoded); {
	case errors.Is(err, pgx.ErrNoRows):
		return false, false, nil
	case err != nil:
		return false, false, fmt.Errorf("read comment anchor %s under its owner: %w", id, err)
	}
	var anchor model.Anchor
	if err := model.DecodeAnchor(encoded, &anchor); err != nil {
		return false, false, fmt.Errorf("decode comment anchor block: %w", err)
	}

	joined, ledger := s.Join(ctx, tx)
	defer ledger.Discard()
	blockID, err := s.BlockForQuote(joined, anchor.ArtifactID, anchor.Quote)
	var ambiguous *pmdoc.ErrTargetAmbiguous
	switch {
	case errors.Is(err, pmdoc.ErrTargetNotFound), errors.As(err, &ambiguous):
		return false, true, tx.Rollback(ctx)
	case err != nil:
		return false, false, fmt.Errorf("resolve comment anchor %s: %w", id, err)
	case blockID == "":
		return false, true, tx.Rollback(ctx)
	}

	command, err := tx.Exec(ctx, `
		update comments
		set anchor = jsonb_set(anchor, '{block_id}', to_jsonb($2::text), true)
		where id = $1 and nullif(anchor->>'block_id', '') is null
	`, id, blockID)
	if err != nil {
		return false, false, fmt.Errorf("update comment anchor %s: %w", id, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, false, fmt.Errorf("commit the comment anchor %s backfill: %w", id, err)
	}
	return command.RowsAffected() > 0, false, nil
}
