package mergebotstore

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func stagingProgressMatches(ctx context.Context, tx pgx.Tx, repo string, id uuid.UUID, expected mergebot.StagingProgress) (bool, error) {
	var sha string
	var sent, completed *time.Time
	var resultRecorded bool
	err := tx.QueryRow(ctx, `select coalesce(s.sha,''),p.sent_at,p.completed_at,p.terminal_result is not null
		from merge_bot_stagings s left join merge_bot_staging_pushes p on p.repo=s.repo and p.staging=s.id and p.n=$3
		where s.repo=$1 and s.id=$2`, repo, id, expected.Push).Scan(&sha, &sent, &completed, &resultRecorded)
	if err != nil {
		return false, err
	}
	var sentAt, completedAt time.Time
	if sent != nil {
		sentAt = *sent
	}
	if completed != nil {
		completedAt = *completed
	}
	return sha == expected.SHA && sentAt.Equal(expected.SentAt) && completedAt.Equal(expected.CompletedAt) && resultRecorded == expected.ResultRecorded, nil
}
