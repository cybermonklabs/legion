package mergebotstore

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// QueueSettings is repo's merge_queue rule as the merge window's last complete read of its rules
// recorded it (merge_window_repositories), each setting 0 where that read found none and both 0
// before the first read.
func (s *Store) QueueSettings(ctx context.Context, repo string) (mergebot.QueueSettings, error) {
	var q mergebot.QueueSettings
	err := s.pool.QueryRow(ctx, `select
			coalesce((select max_entries_to_build from merge_window_repositories where repo = $1), 0),
			coalesce((select max_entries_to_merge from merge_window_repositories where repo = $1), 0)`, repo).Scan(&q.Build, &q.Merge)
	return q, err
}
