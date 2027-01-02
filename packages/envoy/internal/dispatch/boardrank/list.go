package boardrank

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

type boardRanks struct {
	q       Queryer
	self    string
	project string
}

func (r boardRanks) Next(ctx context.Context, after, before string) (string, error) {
	if before == "" {
		return r.read(ctx, " and rank > $2::text", "rank", after)
	}
	return r.read(ctx, " and rank > $2::text and rank < $3::text", "rank", after, before)
}

func (r boardRanks) Previous(ctx context.Context, before string) (string, error) {
	return r.read(ctx, " and rank < $2::text", "rank desc", before)
}

func (r boardRanks) Last(ctx context.Context) (string, error) {
	return r.read(ctx, "", "rank desc")
}

func (r boardRanks) read(ctx context.Context, bounds, order string, args ...any) (string, error) {
	args = append([]any{r.self}, args...)
	if r.project != "" {
		args = append(args, r.project)
		bounds += fmt.Sprintf(" and project_key = $%d", len(args))
	}
	var value string
	err := r.q.QueryRow(ctx, `select rank from issues where key <> $1`+bounds+` order by `+order+` limit 1`, args...).Scan(&value)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil && r.self == "" {
		return "", fmt.Errorf("read the board ranks of project %s: %w", r.project, err)
	}
	if err != nil {
		return "", fmt.Errorf("read the board ranks beside %s: %w", r.self, err)
	}
	return value, nil
}
