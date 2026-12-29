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

type AnchorBlockBackfill struct {
	Asks     int
	Comments int
	Skipped  int
}

func (s *Service) BackfillAnchorBlocks(ctx context.Context) (AnchorBlockBackfill, error) {
	ctx = poolguard.WithTransactionTracking(ctx)
	var result AnchorBlockBackfill
	for _, target := range []struct {
		table string
		kind  refs.ItemKind
		count *int
	}{
		{table: "asks", kind: refs.ItemAsk, count: &result.Asks},
		{table: "comments", kind: refs.ItemComment, count: &result.Comments},
	} {
		updated, skipped, err := s.backfillAnchorBlocks(ctx, target.table, target.kind)
		if err != nil {
			return AnchorBlockBackfill{}, err
		}
		*target.count = updated
		result.Skipped += skipped
	}
	return result, nil
}

func (s *Service) backfillAnchorBlocks(ctx context.Context, table string, kind refs.ItemKind) (int, int, error) {
	candidates, err := s.anchorBlockCandidates(ctx, table)
	if err != nil {
		return 0, 0, err
	}
	updated := 0
	skipped := 0
	for _, id := range candidates {
		rowUpdated, rowSkipped, err := s.backfillAnchorBlock(ctx, table, kind, id)
		if err != nil {
			return 0, 0, err
		}
		if rowUpdated {
			updated++
		}
		if rowSkipped {
			skipped++
		}
	}
	return updated, skipped, nil
}

func (s *Service) anchorBlockCandidates(ctx context.Context, table string) ([]string, error) {
	rows, err := s.store.Pool.Query(ctx, fmt.Sprintf(`
		select id::text
		from %s
		where anchor is not null and nullif(anchor->>'block_id', '') is null
		order by id
	`, table))
	if err != nil {
		return nil, fmt.Errorf("list %s anchor blocks: %w", table, err)
	}
	defer rows.Close()

	var candidates []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan %s anchor block: %w", table, err)
		}
		candidates = append(candidates, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate %s anchor blocks: %w", table, err)
	}
	return candidates, nil
}

func (s *Service) backfillAnchorBlock(ctx context.Context, table string, kind refs.ItemKind, id string) (updated, skipped bool, err error) {
	var found bool
	err = s.store.Pool.InBackground(ctx, store.BackgroundStep{
		Name: "anchor-block-backfill", Subject: id, Hold: -1, OutsidePlaces: true,
		Opening: func(ctx context.Context, tx pgx.Tx, _ int) (err error) {
			if found, err = refs.LockItemOwner(ctx, tx, kind, id); err != nil {
				return fmt.Errorf("lock the owner of %s anchor %s: %w", table, id, err)
			}
			return nil
		},
		Work: func(ctx context.Context, tx pgx.Tx) (err error) {
			if !found {
				return tx.Rollback(ctx)
			}
			updated, skipped, err = s.pinAnchorBlock(ctx, tx, table, id)
			return err
		},
	})
	if err != nil {
		return false, false, err
	}
	return updated, skipped, nil
}

func (s *Service) pinAnchorBlock(ctx context.Context, tx pgx.Tx, table, id string) (updated, skipped bool, err error) {
	var encoded []byte
	switch err := tx.QueryRow(ctx, fmt.Sprintf(`
		select anchor
		from %s
		where id = $1 and anchor is not null and nullif(anchor->>'block_id', '') is null
	`, table), id).Scan(&encoded); {
	case errors.Is(err, pgx.ErrNoRows):
		return false, false, nil
	case err != nil:
		return false, false, fmt.Errorf("read %s anchor %s under its owner: %w", table, id, err)
	}
	var anchor model.Anchor
	if err := model.DecodeAnchor(encoded, &anchor); err != nil {
		return false, false, fmt.Errorf("decode %s anchor block: %w", table, err)
	}

	joined, ledger := s.Join(ctx, tx)
	defer ledger.Discard()
	blockID, err := s.BlockForQuote(joined, anchor.ArtifactID, anchor.Quote)
	var ambiguous *pmdoc.ErrTargetAmbiguous
	switch {
	case errors.Is(err, pmdoc.ErrTargetNotFound), errors.As(err, &ambiguous):
		return false, true, tx.Rollback(ctx)
	case err != nil:
		return false, false, fmt.Errorf("resolve %s anchor %s: %w", table, id, err)
	case blockID == "":
		return false, true, tx.Rollback(ctx)
	}

	command, err := tx.Exec(ctx, fmt.Sprintf(`
		update %s
		set anchor = jsonb_set(anchor, '{block_id}', to_jsonb($2::text), true)
		where id = $1 and nullif(anchor->>'block_id', '') is null
	`, table), id, blockID)
	if err != nil {
		return false, false, fmt.Errorf("update %s anchor %s: %w", table, id, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, false, fmt.Errorf("commit the %s anchor %s backfill: %w", table, id, err)
	}
	return command.RowsAffected() > 0, false, nil
}
