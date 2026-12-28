package linearhistory

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func deployCommit(head string, runID int64) string {
	if commitid.Valid(head) {
		return head
	}
	return fmt.Sprintf("%040x", runID)
}

type Shipping struct {
	Applies []delivery.Apply
	Shipped map[int]int64
}

func ShipLinearly(ctx context.Context, pool *store.Pool, settings delivery.DeliverySettings) (Shipping, error) {
	repo := settings.DeployRepo
	rows, err := delivery.ReadApplyRows(ctx, pool, settings, time.Unix(0, 0))
	if err != nil {
		return Shipping{}, fmt.Errorf("read the deploy runs of %s: %w", repo, err)
	}
	if rows.ReachedBound() {
		return Shipping{}, fmt.Errorf("the deploy runs of %s reach the bound of one read (%d runs): a linear history this large is refused, not attributed in part", repo, len(rows.Runs))
	}
	shipping := Shipping{Applies: delivery.ProductionApplies(rows.Runs, rows.Jobs, settings.Production()).Applies, Shipped: map[int]int64{}}
	heads := make(map[int64]string, len(rows.Runs))
	for _, run := range rows.Runs {
		heads[run.RunID] = run.HeadSHA
	}
	runs, commits, at := make([]int64, len(shipping.Applies)), make([]string, len(shipping.Applies)), make([]time.Time, len(shipping.Applies))
	for i, apply := range shipping.Applies {
		runs[i], commits[i], at[i] = apply.RunID, deployCommit(heads[apply.RunID], apply.RunID), apply.CompletedAt
	}
	actor := fmt.Sprintf(`{"kind":%q,"id":%q}`, delivery.DeployedEventActor.Kind, delivery.DeployedEventActor.ID)
	if _, err := pool.Exec(ctx, `
		insert into deploys (repo, program, commit_sha, deployed_at, source, run_id, url, recorded_by, run_completed_at, fanned_out_at)
		select lower($1), 'delivery', commit, at, 'delivery_run', run, '', $5::jsonb, at, at
		from unnest($2::bigint[], $3::text[], $4::timestamptz[]) with ordinality as applied(run, commit, at, i)
		order by applied.i
		on conflict (source, run_id) where run_id is not null do nothing`,
		repo, runs, commits, at, actor); err != nil {
		return Shipping{}, fmt.Errorf("record the deploys of %s: %w", repo, err)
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
	// The columns are there a release before the triggers that keep them equal to pull_request_deploys.
	var inlineAttribution bool
	if err := pool.QueryRow(ctx, `
		select exists (
			select from pg_catalog.pg_trigger
			where tgrelid = 'public.delivery_pull_requests'::regclass and tgname = 'delivery_pull_requests_mirror'
		)`).Scan(&inlineAttribution); err != nil {
		return Shipping{}, fmt.Errorf("read the deploy attribution storage of %s: %w", repo, err)
	}
	attribution := `
			insert into pull_request_deploys (repo, number, merge_sha, deploy_id)
			select lower($1), shipped.number, shipped.merge, d.id
			from shipped join deploys d on d.source = 'delivery_run' and d.run_id = shipped.run
			returning number`
	if inlineAttribution {
		attribution = `
			update delivery_pull_requests pr
			set deploy_id = d.id, deploy_merge_sha = shipped.merge, deploy_attributed_at = now()
			from shipped join deploys d on d.source = 'delivery_run' and d.run_id = shipped.run
			where lower(pr.repo) = lower($1) and pr.number = shipped.number
			returning pr.number`
	}
	if _, err := pool.Exec(ctx, `
		with shipped as (
			select * from unnest($2::int[], $3::text[], $4::timestamptz[], $5::bigint[]) with ordinality as pr(number, merge, merged, run, i)
		), attributed as (`+attribution+`
		)
		select delivery_change_log('pull_request', null::text, $1::text, shipped.number::text, shipped.merged, shipped.merged)
		from attributed join shipped on shipped.number = attributed.number
		order by shipped.i`,
		repo, numbers, merges, merged, shippedBy); err != nil {
		return Shipping{}, fmt.Errorf("attribute the pull requests of %s: %w", repo, err)
	}
	return shipping, nil
}
