package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubreads"
)

const gitHubReadAttemptTimeout = 5 * time.Second

type GitHubReadAttempts struct {
	pool *Pool
}

func NewGitHubReadAttempts(pool *Pool) *GitHubReadAttempts { return &GitHubReadAttempts{pool: pool} }

func (g *GitHubReadAttempts) Record(ctx context.Context, read githubreads.Read, succeeded bool, cause string) error {
	ctx, cancel := context.WithTimeout(ctx, gitHubReadAttemptTimeout)
	defer cancel()
	var stored *string
	if !succeeded {
		stored = &cause
	}
	if _, err := g.pool.Exec(ctx, `insert into github_read_attempts (read, at, succeeded, cause) values ($1, now(), $2, $3)
		on conflict (read) do update set at = excluded.at, succeeded = excluded.succeeded, cause = excluded.cause`,
		string(read), succeeded, stored); err != nil {
		return fmt.Errorf("record the newest attempt of GitHub read %s: %w", read, err)
	}
	return nil
}

func (g *GitHubReadAttempts) All(ctx context.Context) ([]githubreads.Recorded, error) {
	ctx, cancel := context.WithTimeout(ctx, gitHubReadAttemptTimeout)
	defer cancel()
	rows, err := g.pool.Query(ctx, `select read, at, succeeded, coalesce(cause, '') from github_read_attempts`)
	if err != nil {
		return nil, fmt.Errorf("read the GitHub read attempts: %w", err)
	}
	recorded, err := pgx.CollectRows(rows, pgx.RowToStructByPos[githubreads.Recorded])
	if err != nil {
		return nil, fmt.Errorf("read the GitHub read attempts: %w", err)
	}
	return recorded, nil
}
