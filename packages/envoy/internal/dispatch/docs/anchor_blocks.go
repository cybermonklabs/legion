package docs

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/poolguard"
)

// AnchorBlockBackfill reports how many legacy anchor rows gained their stable block identity.
type AnchorBlockBackfill struct {
	Asks     int
	Comments int
	Skipped  int
}

// BackfillAnchorBlocks resolves legacy quote anchors that still have one matching passage.
// Rows with a missing or ambiguous quote stay unchanged, so the command is idempotent and never
// guesses a block for an old row.
//
// It writes comment and ask rows while the server serves them, so it takes each row's owner
// lock before it writes that row, as every other serving writer of an item row does
// (refs.LockItemOwner, api's item-writer census): one transaction per row, the lock first and
// the update last (backfillAnchorBlock).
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

func (s *Service) backfillAnchorBlock(ctx context.Context, table string, kind refs.ItemKind, id string) (bool, bool, error) {
	return s.backfillAnchorBlockOnce(ctx, table, kind, id)
}

// backfillAnchorBlockOnce is backfillAnchorBlock's transaction.
func (s *Service) backfillAnchorBlockOnce(ctx context.Context, table string, kind refs.ItemKind, id string) (bool, bool, error) {
	// The owner is held before BEGIN, so a wait for another writer of it spans no transaction.
	tx, err := refs.BeginUnderSourceOwner(ctx, s.store.Pool, string(kind), id)
	if err != nil {
		return false, false, fmt.Errorf("begin the %s anchor %s backfill: %w", table, id, err)
	}
	defer tx.Rollback(ctx)

	switch found, err := refs.LockItemOwner(ctx, tx, kind, id); {
	case err != nil:
		return false, false, fmt.Errorf("lock the owner of %s anchor %s: %w", table, id, err)
	case !found:
		return false, false, nil
	}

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
		return false, true, nil
	case err != nil:
		return false, false, fmt.Errorf("resolve %s anchor %s: %w", table, id, err)
	case blockID == "":
		return false, true, nil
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
