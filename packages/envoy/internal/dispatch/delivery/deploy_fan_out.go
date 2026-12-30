package delivery

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const DeployFanOutBatch = 50

const DeployFanOutScan = time.Minute

func RunDeployFanOut(ctx context.Context, pool *store.Pool, broker *events.Broker, wake <-chan struct{}) {
	scan := time.NewTicker(DeployFanOutScan)
	defer scan.Stop()
	for {
		appended, err := FanOutDeploys(ctx, pool, broker)
		if err != nil && ctx.Err() == nil {
			slog.Error("dispatch delivery: announce recorded deploys; the next scan tries again", "error", err)
		}
		if appended > 0 {
			slog.Info("dispatch delivery: announced recorded deploys", "events", appended)
		}
		select {
		case <-ctx.Done():
			return
		case <-wake:
		case <-scan.C:
		}
	}
}

func FanOutDeploys(ctx context.Context, pool *store.Pool, broker *events.Broker) (int, error) {
	total := 0
	for {
		appended, worked, err := fanOutBatch(ctx, pool, broker)
		total += appended
		if err != nil || !worked {
			return total, err
		}
	}
}

func fanOutBatch(ctx context.Context, pool *store.Pool, broker *events.Broker) (appended int, worked bool, err error) {
	var passed int64
	for {
		attempt, err := fanOutDeployAfter(ctx, pool, broker, passed)
		switch {
		case err != nil || attempt.deploy == 0:
			return 0, false, err
		case attempt.applied:
			return attempt.appended, true, nil
		case attempt.held:
			passed = attempt.deploy
		}
	}
}

type fanOutAttempt struct {
	deploy        int64
	appended      int
	applied, held bool
}

func fanOutDeployAfter(ctx context.Context, pool *store.Pool, broker *events.Broker, passed int64) (fanOutAttempt, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return fanOutAttempt{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var id int64
	var repo, program string
	var before *string
	err = tx.QueryRow(ctx, `select id, repo, program, fan_out_cursor from deploys
		where fanned_out_at is null and id > $1 order by id limit 1`, passed).Scan(&id, &repo, &program, &before)
	if errors.Is(err, pgx.ErrNoRows) {
		return fanOutAttempt{}, nil
	}
	if err != nil {
		return fanOutAttempt{}, err
	}
	after := ""
	if before != nil {
		after = *before
	}
	issues, err := liveCheckIssues(ctx, tx, repo, program, after, DeployFanOutBatch)
	if err != nil {
		return fanOutAttempt{}, err
	}
	owners := make([]model.Event, len(issues))
	for index := range issues {
		owners[index].IssueKey = &issues[index]
	}
	if err := broker.LockOwners(ctx, tx, owners...); err != nil {
		return fanOutAttempt{}, err
	}
	var cursor *string
	var owed bool
	deploy, err := scanDeploy(tx.QueryRow(ctx, `select `+deployColumns+`, fan_out_cursor, fanned_out_at is null from deploys
		where id = $1 for no key update skip locked`, id), &cursor, &owed)
	if errors.Is(err, pgx.ErrNoRows) {
		return fanOutAttempt{deploy: id, held: true}, nil
	}
	if err != nil {
		return fanOutAttempt{}, err
	}
	if !owed || !sameText(cursor, before) || deploy.Repo != repo || deploy.Program != program {
		return fanOutAttempt{deploy: id}, nil
	}
	recorded := make([]model.Event, 0, len(owners))
	for _, owner := range owners {
		owner.Type, owner.Actor = "deploy.recorded", deploy.RecordedBy
		owner.Payload = struct {
			Repo       string    `json:"repo"`
			Program    string    `json:"program"`
			Commit     string    `json:"commit"`
			DeployedAt time.Time `json:"deployed_at"`
			Source     string    `json:"source"`
		}{deploy.Repo, deploy.Program, deploy.Commit, deploy.DeployedAt, deploy.Source}
		event, err := broker.Append(ctx, tx, owner)
		if err != nil {
			return fanOutAttempt{}, err
		}
		recorded = append(recorded, event)
	}
	if len(issues) < DeployFanOutBatch {
		_, err = tx.Exec(ctx, `update deploys set fanned_out_at = now(), fan_out_cursor = null where id = $1`, deploy.ID)
	} else {
		_, err = tx.Exec(ctx, `update deploys set fan_out_cursor = $2 where id = $1`, deploy.ID, issues[len(issues)-1])
	}
	if err != nil {
		return fanOutAttempt{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return fanOutAttempt{}, err
	}
	for _, event := range recorded {
		broker.Publish(event)
	}
	return fanOutAttempt{deploy: id, appended: len(recorded), applied: true}, nil
}

func liveCheckIssues(ctx context.Context, q store.Queryer, repo, program, after string, limit int) ([]string, error) {
	rows, err := q.Query(ctx, `with recursive subjects as (
			select distinct candidate.issue_key as key
			from check_results r
			cross join lateral (values (r.issue_key), (r.check_issue_key)) candidate(issue_key)
			join issues issue on issue.key = candidate.issue_key and issue.closed_at is null and issue.key > $3
			where r.check_subject in ('production', 'graph')
				and (r.check_program = $1 or r.check_program = '')
				and not exists (select 1 from check_result_retractions x where x.result_id = r.id)
		), `+refs.IssueRepoTerms+`
		select i.key
		from issues i `+refs.IssueRepoJoin+`
		where i.key in (select key from subjects)
			and not `+refs.IssueRepoTooDeep+` and lower(`+refs.IssueRepoResolved+`) = lower($2)
		order by i.key
		limit $4`, program, repo, after, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
