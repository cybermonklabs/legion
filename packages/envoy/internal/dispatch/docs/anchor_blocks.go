package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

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
