package delivery

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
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
	var (
		deploy   displaymodel.Deploy
		issues   []string
		limit    int
		recorded []model.Event
	)
	err = pool.InBackground(ctx, store.BackgroundStep{
		Name: "deploy-fan-out",
		Opening: func(ctx context.Context, tx pgx.Tx, most int) error {
			limit = DeployFanOutBatch
			if most > 0 {
				limit = min(limit, most)
			}
			worked = false
			var cursor *string
			var err error
			deploy, err = scanDeploy(tx.QueryRow(ctx, `select `+deployColumns+`, fan_out_cursor from deploys
				where fanned_out_at is null order by id limit 1 for no key update skip locked`), &cursor)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			worked = true
			after := ""
			if cursor != nil {
				after = *cursor
			}
			if issues, err = liveCheckIssues(ctx, tx, deploy.Repo, deploy.Program, after, limit); err != nil {
				return err
			}
			owners := make([]store.Owner, len(issues))
			for index, issue := range issues {
				owners[index] = store.IssueOwner(issue)
			}
			return store.LockOwners(ctx, tx, owners...)
		},
		Work: func(ctx context.Context, tx pgx.Tx) error {
			if !worked {
				return nil
			}
			for index := range issues {
				event, err := broker.Append(ctx, tx, model.Event{
					IssueKey: &issues[index], Type: "deploy.recorded", Actor: deploy.RecordedBy,
					Payload: struct {
						Repo       string    `json:"repo"`
						Program    string    `json:"program"`
						Commit     string    `json:"commit"`
						DeployedAt time.Time `json:"deployed_at"`
						Source     string    `json:"source"`
					}{deploy.Repo, deploy.Program, deploy.Commit, deploy.DeployedAt, deploy.Source},
				})
				if err != nil {
					return err
				}
				recorded = append(recorded, event)
			}
			if len(issues) < limit {
				_, err := tx.Exec(ctx, `update deploys set fanned_out_at = now(), fan_out_cursor = null where id = $1`, deploy.ID)
				return err
			}
			_, err := tx.Exec(ctx, `update deploys set fan_out_cursor = $2 where id = $1`, deploy.ID, issues[len(issues)-1])
			return err
		},
	})
	if err != nil {
		return 0, false, err
	}
	for _, event := range recorded {
		broker.Publish(event)
	}
	return len(recorded), worked, nil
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
