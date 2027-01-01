package linearhistory

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

func deployCommit(head string, runID int64) string {
	if commitid.Valid(head) {
		return head
	}
	return fmt.Sprintf("%040x", runID)
}

func deployRuns(ctx context.Context, pool *store.Pool, repo string) ([]delivery.DeliveryRun, error) {
	rows, err := pool.Query(ctx, `
		select `+delivery.RunColumns+` from delivery_runs
		where repo = $1 and kind = 'deploy' and head_branch = 'main'
		order by coalesce(created_at, started_at), run_id`, repo)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (delivery.DeliveryRun, error) { return delivery.ScanRun(row) })
}

func pointNewestDeploy(ctx context.Context, pool *store.Pool, repo string) error {
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := advisorystore.LockDeployProgramSet(repo, advisorystore.Shared).Exec(ctx, tx); err != nil {
			return err
		}
		if _, err := advisorystore.LockDeployProgram(repo, "delivery", advisorystore.Exclusive).Exec(ctx, tx); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update deploys set current = false where repo = $1 and program = 'delivery' and current`, repo); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update deploys set current = true where id = (select id from deploys
			where repo = $1 and program = 'delivery' order by deployed_at desc, id desc limit 1)`, repo)
		return err
	})
}

type Shipping struct {
	Applies []delivery.Apply
	Shipped map[int]int64
}

func ShipLinearly(ctx context.Context, pool *store.Pool, settings delivery.DeliverySettings) (Shipping, error) {
	repo := settings.DeployRepo
	runs, err := deployRuns(ctx, pool, repo)
	if err != nil {
		return Shipping{}, fmt.Errorf("read the deploy runs of %s: %w", repo, err)
	}
	ids, heads := make([]int64, len(runs)), make(map[int64]string, len(runs))
	for i, run := range runs {
		ids[i], heads[run.RunID] = run.RunID, run.HeadSHA
	}
	jobs, err := delivery.ListRunJobsForRuns(ctx, pool, repo, ids, settings.Production().JudgedJobNames())
	if err != nil {
		return Shipping{}, fmt.Errorf("read the deploy runs' jobs of %s: %w", repo, err)
	}
	shipping := Shipping{Applies: delivery.ProductionApplies(runs, jobs, settings.Production()).Applies, Shipped: map[int]int64{}}
	applied, commits, at := make([]int64, len(shipping.Applies)), make([]string, len(shipping.Applies)), make([]time.Time, len(shipping.Applies))
	for i, apply := range shipping.Applies {
		applied[i], commits[i], at[i] = apply.RunID, deployCommit(heads[apply.RunID], apply.RunID), apply.CompletedAt
	}
	actor := fmt.Sprintf(`{"kind":%q,"id":%q}`, delivery.DeployedEventActor.Kind, delivery.DeployedEventActor.ID)
	if _, err := pool.Exec(ctx, `
		insert into deploys (repo, program, commit_sha, deployed_at, source, run_id, url, recorded_by, run_completed_at, fanned_out_at)
		select lower($1), 'delivery', commit, at, 'delivery_run', run, '', $5::jsonb, at, at
		from unnest($2::bigint[], $3::text[], $4::timestamptz[]) with ordinality as applied(run, commit, at, i)
		order by applied.i
		on conflict (source, run_id) where run_id is not null do nothing`,
		repo, applied, commits, at, actor); err != nil {
		return Shipping{}, fmt.Errorf("record the deploys of %s: %w", repo, err)
	}
	if err := pointNewestDeploy(ctx, pool, strings.ToLower(repo)); err != nil {
		return Shipping{}, fmt.Errorf("keep the current deploy of %s: %w", repo, err)
	}
	prs, err := pool.Query(ctx, `
		select number, merged_at, coalesce(merge_commit_sha, '') from delivery_pull_requests
		where lower(repo) = lower($1) and merged_at is not null
		order by merged_at, (repo || '#' || number) collate "C"`, repo)
	if err != nil {
		return Shipping{}, fmt.Errorf("read the pull requests of %s: %w", repo, err)
	}
	defer prs.Close()
	var numbers []int32
	var merges []string
	var merged []time.Time
	var shippedBy []int64
	for prs.Next() {
		var number int32
		var mergedAt time.Time
		var merge string
		if err := prs.Scan(&number, &mergedAt, &merge); err != nil {
			return Shipping{}, fmt.Errorf("read the pull requests of %s: %w", repo, err)
		}
		holder := slices.IndexFunc(shipping.Applies, func(apply delivery.Apply) bool { return apply.CreatedAt.After(mergedAt) })
		if holder < 0 {
			continue
		}
		if merge == "" {
			merge = fmt.Sprintf("%040x", number)
		}
		run := shipping.Applies[holder].RunID
		shipping.Shipped[int(number)] = run
		numbers, merges, merged, shippedBy = append(numbers, number), append(merges, merge), append(merged, mergedAt), append(shippedBy, run)
	}
	if err := prs.Err(); err != nil {
		return Shipping{}, fmt.Errorf("read the pull requests of %s: %w", repo, err)
	}
	if _, err := pool.Exec(ctx, `
		with shipped as (
			select * from unnest($2::int[], $3::text[], $4::timestamptz[], $5::bigint[]) with ordinality as pr(number, merge, merged, run, i)
		), attributed as (
			insert into pull_request_deploys (repo, number, merge_sha, deploy_id)
			select lower($1), shipped.number, shipped.merge, d.id
			from shipped join deploys d on d.source = 'delivery_run' and d.run_id = shipped.run
			returning number
		)
		select `+advisorystore.DeliveryChangeLogCall(`'pull_request'`, "null::text", "$1::text", "shipped.number::text", "shipped.merged", "shipped.merged")+`
		from attributed join shipped on shipped.number = attributed.number
		order by shipped.i`,
		repo, numbers, merges, merged, shippedBy); err != nil {
		return Shipping{}, fmt.Errorf("attribute the pull requests of %s: %w", repo, err)
	}
	return shipping, nil
}
