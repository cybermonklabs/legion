package delivery

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// writeWindowMergeableRead keeps the ordinary census's answer for rollback readers.
// started is the database time immediately before the GitHub query. The caller
// holds the facts row lock and has checked its event fence.
func writeWindowMergeableRead(ctx context.Context, tx pgx.Tx, repo string, number int, head, base, answer string, started time.Time) error {
	_, err := tx.Exec(ctx, `
		update pull_request_window_facts
		set conflicting_head = case $5::text when 'CONFLICTING' then $3 when 'MERGEABLE' then null else conflicting_head end,
			conflicting_base_ref = case $5::text when 'CONFLICTING' then $4 when 'MERGEABLE' then null else conflicting_base_ref end,
			mergeable_head = case $5::text when 'MERGEABLE' then $3 else null end,
			mergeable_base_ref = case $5::text when 'MERGEABLE' then $4 else null end,
			mergeable_read_at = $6
		where repo = $1 and number = $2 and head_sha = $3`, repo, number, head, base, answer, started)
	return err
}
