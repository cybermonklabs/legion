package githubreads

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const attemptTimeout = 5 * time.Second

// Attempts is the record of each read's newest attempt, in github_read_attempts.
type Attempts struct {
	pool *store.Pool
}

func NewAttempts(pool *store.Pool) *Attempts { return &Attempts{pool: pool} }

// Record keeps of a failure only what anyone may read of it (Failure.Public).
func (a *Attempts) Record(ctx context.Context, read Read, succeeded bool, failure Failure) error {
	ctx, cancel := context.WithTimeout(ctx, attemptTimeout)
	defer cancel()
	var stored *string
	if !succeeded {
		stored = new(failure.Public())
	}
	if _, err := a.pool.Exec(ctx, `insert into github_read_attempts (read, at, succeeded, cause) values ($1, now(), $2, $3)
		on conflict (read) do update set at = excluded.at, succeeded = excluded.succeeded, cause = excluded.cause`,
		string(read), succeeded, stored); err != nil {
		return fmt.Errorf("record the newest attempt of GitHub read %s: %w", read, err)
	}
	return nil
}

func (a *Attempts) All(ctx context.Context) ([]Recorded, error) {
	ctx, cancel := context.WithTimeout(ctx, attemptTimeout)
	defer cancel()
	rows, err := a.pool.Query(ctx, `select read, at, succeeded, coalesce(cause, '') from github_read_attempts`)
	if err != nil {
		return nil, fmt.Errorf("read the GitHub read attempts: %w", err)
	}
	recorded, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Recorded])
	if err != nil {
		return nil, fmt.Errorf("read the GitHub read attempts: %w", err)
	}
	return recorded, nil
}
