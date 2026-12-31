package mergebotstore

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
)

func recordForkDepartures(ctx context.Context, tx pgx.Tx, g mergebot.Group) error {
	if g.Mode != mergebot.ModeStage && g.Mode != mergebot.ModeLand {
		return nil
	}
	for _, left := range g.LeftOut {
		if left.Reason != mergebot.LeftOutFromFork {
			continue
		}
		if _, err := tx.Exec(ctx, `insert into merge_bot_staging_left(repo,staging,number,head,issue_key,reason,run,test,named_pull_requests)
			select $1,$2,$3,$4,$5,$6,0,'','{}'
			where not exists (select from merge_bot_staging_left where repo=$1 and number=$3 and head=$4 and reason=$6)`,
			g.Repo, g.ID, left.Number, left.Head, left.Rank.IssueKey, mergebot.LeftFromFork); err != nil {
			return fmt.Errorf("record the departure of #%d, a pull request from a fork: %w", left.Number, err)
		}
	}
	return nil
}
