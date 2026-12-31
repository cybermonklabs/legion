package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

func itemRenamesInstalled(ctx context.Context, q Queryer) (bool, error) {
	var installed bool
	if err := q.QueryRow(ctx, `select exists (select from public.schema_migrations where version = 20261230213509)`).Scan(&installed); err != nil {
		return false, fmt.Errorf("read whether a rename of a repository is recorded: %w", err)
	}
	return installed, nil
}

func (s *Store) markRenamedItems(ctx context.Context) error {
	installed, err := itemRenamesInstalled(ctx, s.Pool)
	if err != nil || !installed {
		return err
	}
	rows, err := s.Pool.Query(ctx, `select repository_id from public.pull_request_item_renames group by repository_id order by min(id)`)
	if err != nil {
		return fmt.Errorf("read the renamed repositories: %w", err)
	}
	repositories, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return fmt.Errorf("read the renamed repositories: %w", err)
	}
	var failed []error
	for _, repository := range repositories {
		var passed []int64
		if err := s.Pool.QueryRow(ctx, `select public.pass_pull_request_item_rename($1)`, repository).Scan(&passed); err != nil {
			failed = append(failed, fmt.Errorf("look for open saves of the renamed repository %d: %w", repository, err))
			continue
		}
		if len(passed) == 0 {
			continue
		}
		if _, err := s.Pool.Exec(ctx, `select public.mark_pull_request_item_rename($1, $2)`, repository, passed); err != nil {
			failed = append(failed, fmt.Errorf("mark the pull requests of the renamed repository %d: %w", repository, err))
		}
	}
	return errors.Join(failed...)
}

// OldestItemRename is how long the oldest rename of a repository waits for its pull requests to be marked, and 0 where none does.
func (s *Store) OldestItemRename(ctx context.Context) (time.Duration, error) {
	installed, err := itemRenamesInstalled(ctx, s.Pool)
	if err != nil || !installed {
		return 0, err
	}
	var seconds float64
	if err := s.Pool.QueryRow(ctx, `select coalesce(extract(epoch from clock_timestamp() - min(created_at)), 0)::float8
		from public.pull_request_item_renames`).Scan(&seconds); err != nil {
		return 0, fmt.Errorf("read the oldest rename of a repository: %w", err)
	}
	return time.Duration(seconds * float64(time.Second)), nil
}
