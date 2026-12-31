package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

// AnchorBlockBackfill counts the comments that were given the block of their mark and those whose
// mark stands in no block or in several places, or, once closed, on other words than their quote.
type AnchorBlockBackfill struct {
	Comments int
	Skipped  int
}

// BackfillAnchorBlocks gives the anchor of each comment that names no block the block of its mark.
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
			and not anchor ? 'cleared_block_id'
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
			if _, found, err = refs.LockItemOwner(ctx, tx, refs.ItemComment, id); err != nil {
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
	row := anchoredMark{id: id}
	switch err := tx.QueryRow(ctx, `
		select anchor, `+commentMarkType("comments")+`, not (`+commentsAnchorTarget.open+`)
		from comments
		where id = $1 and anchor is not null and nullif(anchor->>'block_id', '') is null
			and not anchor ? 'cleared_block_id'
	`, id).Scan(&encoded, &row.markType, &row.closed); {
	case errors.Is(err, pgx.ErrNoRows):
		return false, false, nil
	case err != nil:
		return false, false, fmt.Errorf("read comment anchor %s under its owner: %w", id, err)
	}
	if err := model.DecodeAnchor(encoded, &row.anchor); err != nil {
		return false, false, fmt.Errorf("decode comment anchor block: %w", err)
	}

	joined, ledger := s.Join(ctx, tx)
	defer ledger.Discard()
	blockID, err := s.blockOfTheRowsMark(joined, row)
	if err != nil {
		return false, false, fmt.Errorf("find the mark of comment anchor %s: %w", id, err)
	}
	if blockID == "" {
		return false, true, tx.Rollback(ctx)
	}

	command, err := tx.Exec(ctx, `
		update comments
		set anchor = jsonb_set(anchor, '{block_id}', to_jsonb($2::text), true)
		where id = $1 and nullif(anchor->>'block_id', '') is null
			and not anchor ? 'cleared_block_id'
	`, id, blockID)
	if err != nil {
		return false, false, fmt.Errorf("update comment anchor %s: %w", id, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, false, fmt.Errorf("commit the comment anchor %s backfill: %w", id, err)
	}
	return command.RowsAffected() > 0, false, nil
}

func (s *Service) blockOfTheRowsMark(ctx context.Context, row anchoredMark) (string, error) {
	ref := row.markRef()
	tree, err := s.docTree(ctx, row.anchor.ArtifactID)
	if err != nil {
		return "", err
	}
	if len(pmdoc.MarkSpans(tree, ref.Type, ref.ID)) > 1 {
		return "", nil
	}
	anchored, err := readAnchored(tree, MarkKind(ref.Type), ref.ID)
	if errors.Is(err, ErrAnchorMissing) || (err == nil && row.closed && anchored.Quote != row.anchor.Quote) {
		return "", nil
	}
	return anchored.BlockID, err
}

var ErrAnchorArtifactSpellingFillGone = errors.New("the anchor artifact spelling fill has no record to keep its counts in")

func (s *Service) AnchorArtifactSpellingFillDone(ctx context.Context) (bool, error) {
	var done bool
	if err := s.store.Pool.QueryRow(ctx, `select done from anchor_artifact_spelling_fill`).Scan(&done); err != nil {
		return false, fmt.Errorf("read whether the anchor artifact spelling fill is finished: %w",
			store.ProgressRowGone(ErrAnchorArtifactSpellingFillGone, err))
	}
	return done, nil
}

func (s *Service) FillAnchorArtifactSpellings(ctx context.Context) (int64, error) {
	var done bool
	if err := s.store.Pool.QueryRow(ctx, `select done from anchor_artifact_spelling_fill`).Scan(&done); err != nil {
		return 0, fmt.Errorf("read the anchor artifact spelling fill's record: %w",
			store.ProgressRowGone(ErrAnchorArtifactSpellingFillGone, err))
	}
	if done {
		slog.Info("dispatch: the anchor artifact spelling fill has nothing to do: every anchor names its document in the canonical spelling")
		return 0, nil
	}
	if err := s.store.Pool.QueryRow(ctx, `
		update anchor_artifact_spelling_fill set started_at = coalesce(started_at, now())
		returning started_at
	`).Scan(new(time.Time)); err != nil {
		return 0, fmt.Errorf("record the start of the anchor artifact spelling fill: %w",
			store.ProgressRowGone(ErrAnchorArtifactSpellingFillGone, err))
	}

	var rewritten int64
	for _, target := range []anchorSpelling{askAnchorSpelling, commentAnchorSpelling} {
		candidates, err := target.legacy(ctx, s.store.Pool)
		if err != nil {
			return rewritten, err
		}
		for _, id := range candidates {
			written, err := s.respellAnchorArtifact(ctx, target, id)
			if err != nil {
				return rewritten, err
			}
			if written {
				rewritten++
			}
		}
	}

	var respelledComments, respelledAsks int64
	var seconds float64
	if err := s.store.Pool.QueryRow(ctx, `
		update anchor_artifact_spelling_fill set done = true
		returning comments, asks, coalesce(extract(epoch from now() - started_at), 0)
	`).Scan(&respelledComments, &respelledAsks, &seconds); err != nil {
		return rewritten, fmt.Errorf("record the anchor artifact spelling fill finished: %w",
			store.ProgressRowGone(ErrAnchorArtifactSpellingFillGone, err))
	}
	slog.Info("dispatch: the anchor artifact spelling fill finished",
		"comments", respelledComments, "asks", respelledAsks,
		"duration", time.Duration(seconds*float64(time.Second)).Round(time.Millisecond))
	return rewritten, nil
}

type anchorSpelling struct {
	table   string
	kind    refs.ItemKind
	legacy  func(ctx context.Context, q store.Queryer) (ids []string, err error)
	respell func(ctx context.Context, tx pgx.Tx, lock store.OwnerLock, id string) (written bool, err error)
}

var (
	askAnchorSpelling = anchorSpelling{
		table: "asks", kind: refs.ItemAsk, legacy: asks.LegacySpelledAnchorsUnchecked, respell: asks.RespellAnchor,
	}
	commentAnchorSpelling = anchorSpelling{
		table: "comments", kind: refs.ItemComment, legacy: legacySpelledCommentAnchors, respell: respellCommentAnchor,
	}
)

func legacySpelledCommentAnchors(ctx context.Context, q store.Queryer) ([]string, error) {
	rows, err := q.Query(ctx, `select id::text from comments where `+store.LegacyAnchorSpelling("anchor")+` order by id`)
	if err != nil {
		return nil, fmt.Errorf("list the comment anchors spelled in a legacy form: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("list the comment anchors spelled in a legacy form: %w", err)
	}
	return ids, nil
}

func respellCommentAnchor(ctx context.Context, tx pgx.Tx, _ store.OwnerLock, id string) (bool, error) {
	write, needed, err := refs.RespellCommentAnchor(ctx, tx, id)
	if err != nil || !needed {
		return false, err
	}
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		write.Queue(b)
		return nil
	}); err != nil {
		return false, fmt.Errorf("write the canonical spelling of comment anchor %s: %w", id, err)
	}
	return true, nil
}

func (s *Service) respellAnchorArtifact(ctx context.Context, target anchorSpelling, id string) (bool, error) {
	table := target.table
	var lock store.OwnerLock
	var found bool
	tx, err := s.store.Pool.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) (err error) {
		lock, found, err = refs.LockItemOwner(ctx, tx, target.kind, id)
		return err
	})
	if err != nil {
		return false, fmt.Errorf("begin the %s anchor %s spelling: %w", table, id, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if !found {
		return false, nil
	}
	if written, err := target.respell(ctx, tx, lock, id); err != nil || !written {
		return false, err
	}

	if err := tx.QueryRow(ctx, fmt.Sprintf(`
		update anchor_artifact_spelling_fill set %s = %s + 1
		returning %s
	`, table, table, table)).Scan(new(int64)); err != nil {
		return false, fmt.Errorf("count the %s anchor %s on the spelling fill's record: %w",
			table, id, store.ProgressRowGone(ErrAnchorArtifactSpellingFillGone, err))
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("commit the %s anchor %s spelling: %w", table, id, err)
	}
	return true, nil
}
