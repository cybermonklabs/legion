package refs

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	walkIssues    = "issues"
	walkDocuments = "documents"
	walkTexts     = "texts"

	textCopyAtMost = 2 * time.Second

	leftLocked, leftLarge, leftSlow = "locked", "large", "slow"
)

func afterWalk(walk string) string {
	if walk == walkIssues {
		return walkDocuments
	}
	return walkTexts
}

func nextTextOwner(ctx context.Context, tx pgx.Tx, walk, after string) (string, error) {
	query := `select key from issues where key > $1 order by key limit 1`
	if walk == walkDocuments {
		query, after = `select id::text from artifacts where issue_key is null and id > $1::uuid order by id limit 1`, uuidAfter(after)
	}
	var owner string
	if err := tx.QueryRow(ctx, query, after).Scan(&owner); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("read the next of the %s whose texts a copy walks: %w", walk, err)
	}
	return owner, nil
}

func copyInTime(ctx context.Context, tx pgx.Tx, atMost time.Duration, copyTexts func(tx pgx.Tx) error) (stopped string, err error) {
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		return "", fmt.Errorf("set the savepoint of a copy of texts: %w", err)
	}
	defer func() { _ = savepoint.Rollback(ctx) }()
	if err := limitEachStatement(ctx, savepoint, atMost); err != nil {
		return "", err
	}
	err = copyTexts(savepoint)
	switch state := store.ReadSQLState(err); {
	case state.Is(pgerrcode.LockNotAvailable):
		return leftLocked, nil
	case state.Is(pgerrcode.QueryCanceled) && ctx.Err() == nil:
		return leftSlow, nil
	case err != nil:
		return "", err
	}
	if err := savepoint.Commit(ctx); err != nil {
		return "", fmt.Errorf("release the savepoint of a copy of texts: %w", err)
	}
	return "", nil
}

func limitEachStatement(ctx context.Context, tx pgx.Tx, atMost time.Duration) error {
	if _, err := tx.Exec(ctx, `select set_config('statement_timeout', $1, true)`, fmt.Sprintf("%dms", atMost.Milliseconds())); err != nil {
		return fmt.Errorf("limit how long a copy holds a text: %w", err)
	}
	return nil
}
