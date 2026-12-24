package mergebotstore

import (
	"context"

	"github.com/jackc/pgx/v5"
)

func (s *Store) TestedBases(ctx context.Context, repo string, heads []string) (map[string]string, error) {
	if len(heads) == 0 {
		return nil, nil
	}
	rows, err := s.pool.Query(ctx, `
		select head_sha, base_sha from merge_window_merge_groups
		where repo = $1 and head_sha = any($2::text[]) and head_ref <> '' and base_sha <> ''`, repo, heads)
	if err != nil {
		return nil, err
	}
	bases := make(map[string]string, len(heads))
	var head, base string
	_, err = pgx.ForEachRow(rows, []any{&head, &base}, func() error {
		bases[head] = base
		return nil
	})
	return bases, err
}
