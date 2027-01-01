package refs

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

const (
	walkIssues    = "issues"
	walkDocuments = "documents"
	walkTexts     = "texts"

	beforeEveryID = "00000000-0000-0000-0000-000000000000"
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
		query = `select id::text from artifacts where issue_key is null and id > coalesce(nullif($1, ''), '` + beforeEveryID + `')::uuid order by id limit 1`
	}
	var owner string
	if err := tx.QueryRow(ctx, query, after).Scan(&owner); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("read the next of the %s whose texts a copy walks: %w", walk, err)
	}
	return owner, nil
}
