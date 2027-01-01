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
	var lost, rerunSteps int
	var timedOut bool
	err := tx.QueryRow(ctx, `select coalesce(s.sha,''),p.sent_at,p.completed_at,p.timed_out is not null,
 (select count(*) from merge_bot_staging_cancels c where c.repo=s.repo and c.staging=s.id and c.n=$3),
 (select coalesce(sum(1+(r.requested_at is not null)::int+r.advanced::int+(r.completed_at is not null)::int),0)::int
  from merge_bot_staging_reruns r where (r.repo,r.staging,r.n)=(s.repo,s.id,$3))
 from merge_bot_stagings s left join merge_bot_staging_pushes p on p.repo=s.repo and p.staging=s.id and p.n=$3 where s.repo=$1 and s.id=$2`, repo, id, expected.Push).Scan(&sha, &sent, &completed, &timedOut, &lost, &rerunSteps)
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
	return sha == expected.SHA && sentAt.Equal(expected.SentAt) && completedAt.Equal(expected.CompletedAt) && lost == expected.Lost && timedOut == expected.TimedOut &&
		rerunSteps == expected.RerunSteps, nil
}
