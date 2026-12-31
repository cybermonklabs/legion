package mergebotstore

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func leftFromForks(g mergebot.Group) []mergebot.LeftOut {
	if g.Mode != mergebot.ModeStage && g.Mode != mergebot.ModeLand {
		return nil
	}
	return slices.DeleteFunc(slices.Clone(g.LeftOut), func(left mergebot.LeftOut) bool { return left.Reason != mergebot.LeftOutFromFork })
}

func recordForkDepartures(ctx context.Context, tx pgx.Tx, g mergebot.Group, fromForks []mergebot.LeftOut) error {
	for _, left := range fromForks {
		if _, err := tx.Exec(ctx, `insert into merge_bot_staging_left(repo,staging,number,head,issue_key,reason,run,test,named_pull_requests)
			select $1,$2,$3,$4,$5,$6,0,'','{}'
			where not exists (select from merge_bot_staging_left where repo=$1 and number=$3 and head=$4 and reason=$6)`,
			g.Repo, g.ID, left.Number, left.Head, left.Rank.IssueKey, mergebot.LeftFromFork); err != nil {
			return fmt.Errorf("record the departure of #%d, a pull request from a fork: %w", left.Number, err)
		}
	}
	return nil
}
