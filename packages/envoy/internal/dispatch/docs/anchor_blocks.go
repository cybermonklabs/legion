package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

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
			and not anchor ? 'cleared_block_id'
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
	tx, err := s.store.Pool.Begin(ctx)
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
	var markType string
	switch err := tx.QueryRow(ctx, fmt.Sprintf(`
		select anchor, %s
		from %s
		where id = $1 and anchor is not null and nullif(anchor->>'block_id', '') is null
			and not anchor ? 'cleared_block_id'
	`, commentMarkType(table), table), id).Scan(&encoded, &markType); {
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
	blockID, err := s.blockOfTheRowsMark(joined, anchor.ArtifactID, pmdoc.MarkRef{Type: markType, ID: anchor.MarkID})
	if err != nil {
		return false, false, fmt.Errorf("find the mark of %s anchor %s: %w", table, id, err)
	}
	if blockID == "" {
		return false, true, nil
	}

	command, err := tx.Exec(ctx, fmt.Sprintf(`
		update %s
		set anchor = jsonb_set(anchor, '{block_id}', to_jsonb($2::text), true)
		where id = $1 and nullif(anchor->>'block_id', '') is null
			and not anchor ? 'cleared_block_id'
	`, table), id, blockID)
	if err != nil {
		return false, false, fmt.Errorf("update %s anchor %s: %w", table, id, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, false, fmt.Errorf("commit the %s anchor %s backfill: %w", table, id, err)
	}
	return command.RowsAffected() > 0, false, nil
}

func (s *Service) blockOfTheRowsMark(ctx context.Context, artifactID string, ref pmdoc.MarkRef) (string, error) {
	tree, err := s.docTree(ctx, artifactID)
	if err != nil {
		return "", err
	}
	anchored, err := readAnchored(tree, MarkKind(ref.Type), ref.ID)
	if errors.Is(err, ErrAnchorMissing) {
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
	for _, target := range []struct {
		table string
		kind  refs.ItemKind
	}{
		{table: "asks", kind: refs.ItemAsk},
		{table: "comments", kind: refs.ItemComment},
	} {
		candidates, err := s.anchorSpellingCandidates(ctx, target.table)
		if err != nil {
			return rewritten, err
		}
		for _, id := range candidates {
			written, err := s.respellAnchorArtifact(ctx, target.table, target.kind, id)
			if err != nil {
				return rewritten, err
			}
			if written {
				rewritten++
			}
		}
	}

	var comments, asks int64
	var seconds float64
	if err := s.store.Pool.QueryRow(ctx, `
		update anchor_artifact_spelling_fill set done = true
		returning comments, asks, coalesce(extract(epoch from now() - started_at), 0)
	`).Scan(&comments, &asks, &seconds); err != nil {
		return rewritten, fmt.Errorf("record the anchor artifact spelling fill finished: %w",
			store.ProgressRowGone(ErrAnchorArtifactSpellingFillGone, err))
	}
	slog.Info("dispatch: the anchor artifact spelling fill finished",
		"comments", comments, "asks", asks,
		"duration", time.Duration(seconds*float64(time.Second)).Round(time.Millisecond))
	return rewritten, nil
}

func (s *Service) anchorSpellingCandidates(ctx context.Context, table string) ([]string, error) {
	rows, err := s.store.Pool.Query(ctx, fmt.Sprintf(`
		select id::text from %s where %s order by id
	`, table, store.LegacyAnchorSpelling("anchor")))
	if err != nil {
		return nil, fmt.Errorf("list the %s anchors spelled in a legacy form: %w", table, err)
	}
	defer rows.Close()

	var candidates []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan a %s anchor spelled in a legacy form: %w", table, err)
		}
		candidates = append(candidates, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate the %s anchors spelled in a legacy form: %w", table, err)
	}
	return candidates, nil
}

func (s *Service) respellAnchorArtifact(ctx context.Context, table string, kind refs.ItemKind, id string) (bool, error) {
	tx, err := s.store.Pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("begin the %s anchor %s spelling: %w", table, id, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	switch found, err := refs.LockItemOwner(ctx, tx, kind, id); {
	case err != nil:
		return false, fmt.Errorf("lock the owner of %s anchor %s: %w", table, id, err)
	case !found:
		return false, nil
	}

	if table == "comments" {
		write, needed, err := refs.RespellCommentAnchor(ctx, tx, id)
		if err != nil {
			return false, err
		}
		if !needed {
			return false, nil
		}
		if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			write.Queue(b)
			return nil
		}); err != nil {
			return false, fmt.Errorf("write the canonical spelling of comment anchor %s: %w", id, err)
		}
	} else {
		var spelling string
		switch err := tx.QueryRow(ctx, `
			select (anchor->>'artifact_id')::uuid::text from asks
			where id = $1 and `+store.LegacyAnchorSpelling("anchor"), id).Scan(&spelling); {
		case errors.Is(err, pgx.ErrNoRows):
			return false, nil
		case err != nil:
			return false, fmt.Errorf("read ask anchor %s under its owner: %w", id, err)
		}
		if _, err := tx.Exec(ctx, `
			update asks set anchor = jsonb_set(anchor, '{artifact_id}', to_jsonb($2::text))
			where id = $1 and `+store.LegacyAnchorSpelling("anchor"), id, spelling); err != nil {
			return false, fmt.Errorf("write the canonical spelling of ask anchor %s: %w", id, err)
		}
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
