package mergebotstore

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func recordGroupBeforeOwnerFirst(ctx context.Context, pool *store.Pool, broker *events.Broker, g mergebot.Group) (bool, error) {
	if g.Judgement <= 0 {
		return false, fmt.Errorf("record group of %s: judgement %d is not database-issued", g.Repo, g.Judgement)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `insert into merge_bot_judgements (repo, judgement) values ($1, 0)
		on conflict (repo) do nothing`, g.Repo); err != nil {
		return false, err
	}
	var latest int64
	if err := tx.QueryRow(ctx, `select judgement from merge_bot_judgements where repo = $1 for update`, g.Repo).Scan(&latest); err != nil {
		return false, err
	}
	if latest > g.Judgement {
		return false, nil
	}
	isJudgedPass := latest < g.Judgement
	if isJudgedPass && g.PassAt.IsZero() {
		return false, fmt.Errorf("record group of %s: judgement %d has no PassAt", g.Repo, g.Judgement)
	}
	if isJudgedPass {
		if _, err := tx.Exec(ctx, `update merge_bot_judgements set judgement = $2 where repo = $1`, g.Repo, g.Judgement); err != nil {
			return false, err
		}
	}
	rows, err := tx.Query(ctx, `select `+groupColumns+` from merge_bot_groups
		where repo = $1 order by judgement desc, pass_at desc, id desc limit 1`, g.Repo)
	if err != nil {
		return false, err
	}
	groups, err := pgx.CollectRows(rows, scanGroup)
	if err != nil {
		return false, err
	}
	if len(groups) != 0 && mergebot.SameGroup(groups[0], g) {
		return false, tx.Commit(ctx)
	}
	if !isJudgedPass {
		if err := tx.QueryRow(ctx, `select clock_timestamp()`).Scan(&g.PassAt); err != nil {
			return false, err
		}
	}
	members := memberRowsOf(g.Members)
	leftOut := make([]leftOutRow, len(g.LeftOut))
	for k, l := range g.LeftOut {
		leftOut[k] = leftOutRow{Number: l.Number, Head: l.Head, Rank: rankRowOf(l.Rank), Reason: string(l.Reason), Check: l.Check,
			Behind: l.Behind, Fact: l.Fact, OwnReadiness: l.OwnReadiness}
	}
	verdicts := make([]verdictRow, len(g.Verdicts))
	for k, v := range g.Verdicts {
		verdicts[k] = verdictRow(v)
	}
	tag, err := tx.Exec(ctx, `
		insert into merge_bot_groups (repo, id, pass_at, base_sha, members, size, left_out, mode, judgement, waits, verdicts)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
		on conflict (repo, id) do nothing`,
		g.Repo, g.ID, g.PassAt, g.BaseSHA, members, g.Size, leftOut, g.Mode, g.Judgement, string(g.Waits), verdicts)
	if err != nil {
		return false, err
	}
	var recorded []model.Event
	if tag.RowsAffected() == 1 {
		projects, err := events.RepositoryProjects(ctx, tx, g.Repo)
		if err != nil {
			return false, err
		}
		recorded, err = broker.AppendOnProjects(ctx, tx, projects, model.Event{Type: GroupRecordedEventType,
			Actor: model.Actor{Kind: "system", ID: "merge-bot"}, Payload: groupRecordedPayloadOf(g)})
		if err != nil {
			return false, fmt.Errorf("record group of %s: %w", g.Repo, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	for _, event := range recorded {
		broker.Publish(event)
	}
	return tag.RowsAffected() == 1, nil
}
