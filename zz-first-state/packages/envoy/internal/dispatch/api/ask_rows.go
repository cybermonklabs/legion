package api

import (
	"context"

	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"

	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func askWaitingOn(ctx context.Context, q core.Queryer, askID string) (string, error) {
	var waitingOn string
	if err := q.QueryRow(ctx, `select `+inboxsql.WaitingOnExpression+`
		from asks a`+inboxsql.LastReplyJoin+`
		where a.id = $1 and a.state = 'open'`, askID).Scan(&waitingOn); err != nil {
		return "", fmt.Errorf("read ask waiting_on: %w", err)
	}
	return waitingOn, nil
}

var askReadFromByKey = `from asks a
	left join lateral (select id, slug, is_primary from artifacts where id = a.block_artifact_id limit 1) ba on true
	left join lateral (select project_key, slug, name, is_primary from artifacts where id = ` + inboxsql.AskAnchorArtifactID + ` limit 1) aa on true
	left join lateral (select project_key, slug, name, is_primary from artifacts where id = (a.approval->>'artifact_id')::uuid limit 1) pa on true
	left join lateral (select key, project_key, assignee from issues i where i.key = a.issue_key limit 1) i on true
	left join lateral (select project_key from artifacts ar where ar.id = a.artifact_id limit 1) ar on true
	left join lateral (select default_assignee from projects p where p.key = ` + inboxsql.AskOwnerProject + ` limit 1) p on true
	` + inboxsql.LastReplyJoin

func attachAskBacklinkCounts(ctx context.Context, q core.Queryer, who model.Actor, asks []*model.Ask) error {
	if len(asks) == 0 {
		return nil
	}
	counts := map[string]int{}
	batch := &pgx.Batch{}
	if err := refs.QueueAskBacklinkCounts(ctx, batch, who, core.DistinctAskIDs(asks), counts); err != nil {
		return err
	}
	if err := q.SendBatch(ctx, batch).Close(); err != nil {
		return err
	}
	core.ApplyAskBacklinkCounts(asks, counts)
	return nil
}

func queueOneAskCountsAndParts(ctx context.Context, b *pgx.Batch, who model.Actor, askID string) func([]*model.Ask) error {
	if _, atCut := asof.CutFrom(ctx); atCut {
		return core.QueueAskCountsAndParts(ctx, b, who, []string{askID})
	}
	core.QueueLocalSetting(b, "plan_cache_mode", "force_generic_plan")
	apply := core.QueueAskCountsAndParts(ctx, b, who, []string{askID})
	core.QueueLocalSetting(b, "plan_cache_mode", "auto")
	return apply
}
