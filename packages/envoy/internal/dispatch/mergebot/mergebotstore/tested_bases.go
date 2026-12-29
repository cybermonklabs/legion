package mergebotstore

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// endedGroupProvesBase is how long an ended merge group still proves the base that its commit was tested on. The row stays
// for good, since other rows take their pull requests from it, and an older proof counts as none.
const endedGroupProvesBase = 72 * time.Hour

func (s *Store) TestedBases(ctx context.Context, repo string, heads []string) (map[string]string, error) {
	if len(heads) == 0 {
		return nil, nil
	}
	rows, err := s.pool.Query(ctx, `
		select head_sha, base_sha from merge_window_merge_groups
		where repo = $1 and head_sha = any($2::text[]) and head_ref <> '' and base_sha <> ''
			and (destroyed_at is null or destroyed_at >= now() - $3::interval)`, repo, heads, endedGroupProvesBase)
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
