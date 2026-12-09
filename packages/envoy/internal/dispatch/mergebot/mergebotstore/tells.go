package mergebotstore

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// InsertTellTx claims one departure's comment in its caller's transaction. An
// empty commentID records a departure without an issue, or awaits the comment
// queued in that same transaction. A rolled-back comment releases the claim.
func InsertTellTx(ctx context.Context, tx pgx.Tx, left mergebot.StagingLeft, commentID string) (bool, error) {
	tag, err := tx.Exec(ctx, `
		insert into merge_bot_tells (repo, number, head, staging, comment_id)
		values ($1, $2, $3, $4, nullif($5, ''))
		on conflict (repo, number, head, staging) do nothing`,
		left.Repo, left.Number, left.Head, left.Staging, commentID)
	return tag.RowsAffected() == 1, err
}

// StagingModeTx reads the mode of the group this staging tested, not a newer
// group that may already have been recorded while its departures await comment.
func StagingModeTx(ctx context.Context, tx pgx.Tx, left mergebot.StagingLeft) (string, error) {
	var mode string
	err := tx.QueryRow(ctx, `
		select g.mode from merge_bot_stagings s
		join merge_bot_groups g on g.repo=s.repo and g.id=s.group_id
		where s.repo=$1 and s.id=$2`, left.Repo, left.Staging).Scan(&mode)
	return mode, err
}

func (s *Store) UntoldLeft(ctx context.Context, repo string, limit int) ([]mergebot.StagingLeft, error) {
	rows, err := s.pool.Query(ctx, `select l.repo,l.staging,l.number,l.head,l.issue_key,l.reason,l.run,l.test from merge_bot_staging_left l where l.repo=$1 and not exists(select 1 from merge_bot_tells t where t.repo=l.repo and t.number=l.number and t.head=l.head and t.staging=l.staging) order by l.staging,l.number limit $2`, repo, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (mergebot.StagingLeft, error) {
		var l mergebot.StagingLeft
		err := row.Scan(&l.Repo, &l.Staging, &l.Number, &l.Head, &l.IssueKey, &l.Reason, &l.Run, &l.Test)
		return l, err
	})
}
