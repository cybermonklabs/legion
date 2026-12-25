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

func placeholder(format commitid.Format, n int64) string {
	return fmt.Sprintf("%0*x", format.HexLength(), n)
}

func deployCommit(head string, runID int64, format commitid.Format) string {
	if commitid.Valid(head) {
		return head
	}
	return placeholder(format, runID)
}

func commitFormat(repo string, commits []string) (commitid.Format, error) {
	format, example := commitid.SHA1, ""
	for _, commit := range commits {
		named, ok := commitid.FormatOf(commit)
		switch {
		case !ok:
		case example == "":
			format, example = named, commit
		case named != format:
			return commitid.Format{}, fmt.Errorf("the commits of %s are of two object formats, %s is %s and %s is %s, and one repository holds one format",
				repo, example, format.Name(), commit, named.Name())
		}
	}
	return format, nil
}

type mergedPullRequest struct {
	number   int32
	mergedAt time.Time
	merge    string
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
	commits := make([]string, 0, len(rows.Runs))
	for _, run := range rows.Runs {
		heads[run.RunID] = run.HeadSHA
		commits = append(commits, run.HeadSHA)
	}
	prs, err := pool.Query(ctx, `
		select number, merged_at, coalesce(merge_commit_sha, '') from delivery_pull_requests
		where lower(repo) = lower($1) and merged_at is not null
		order by merged_at, (repo || '#' || number) collate "C"`, repo)
	if err != nil {
		return Shipping{}, fmt.Errorf("read the pull requests of %s: %w", repo, err)
	}
	var merged []mergedPullRequest
	for prs.Next() {
		var pr mergedPullRequest
		if err := prs.Scan(&pr.number, &pr.mergedAt, &pr.merge); err != nil {
			prs.Close()
			return Shipping{}, fmt.Errorf("read the pull requests of %s: %w", repo, err)
		}
		merged = append(merged, pr)
		commits = append(commits, pr.merge)
	}
	prs.Close()
	if err := prs.Err(); err != nil {
		return Shipping{}, fmt.Errorf("read the pull requests of %s: %w", repo, err)
	}
	format, err := commitFormat(repo, commits)
	if err != nil {
		return Shipping{}, err
	}
	runs, deployed, at := make([]int64, len(shipping.Applies)), make([]string, len(shipping.Applies)), make([]time.Time, len(shipping.Applies))
	for i, apply := range shipping.Applies {
		runs[i], deployed[i], at[i] = apply.RunID, deployCommit(heads[apply.RunID], apply.RunID, format), apply.CompletedAt
	}
	actor := fmt.Sprintf(`{"kind":%q,"id":%q}`, delivery.DeployedEventActor.Kind, delivery.DeployedEventActor.ID)
	if _, err := pool.Exec(ctx, `
		insert into deploys (repo, program, commit_sha, deployed_at, source, run_id, url, recorded_by, run_completed_at, fanned_out_at)
		select lower($1), 'delivery', commit, at, 'delivery_run', run, '', $5::jsonb, at, at
		from unnest($2::bigint[], $3::text[], $4::timestamptz[]) with ordinality as applied(run, commit, at, i)
		order by applied.i
		on conflict (source, run_id) where run_id is not null do nothing`,
		repo, runs, deployed, at, actor); err != nil {
		return Shipping{}, fmt.Errorf("record the deploys of %s: %w", repo, err)
	}
	var numbers []int32
	var merges []string
	var mergedAt []time.Time
	var shippedBy []int64
	for _, pr := range merged {
		holder := slices.IndexFunc(shipping.Applies, func(apply delivery.Apply) bool { return apply.CreatedAt.After(pr.mergedAt) })
		if holder < 0 {
			continue
		}
		merge := pr.merge
		if merge == "" {
			merge = placeholder(format, int64(pr.number))
		}
		run := shipping.Applies[holder].RunID
		shipping.Shipped[int(pr.number)] = run
		numbers, merges, mergedAt, shippedBy = append(numbers, pr.number), append(merges, merge), append(mergedAt, pr.mergedAt), append(shippedBy, run)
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
		select delivery_change_log('pull_request', null::text, $1::text, shipped.number::text, shipped.merged, shipped.merged)
		from attributed join shipped on shipped.number = attributed.number
		order by shipped.i`,
		repo, numbers, merges, mergedAt, shippedBy); err != nil {
		return Shipping{}, fmt.Errorf("attribute the pull requests of %s: %w", repo, err)
	}
	return shipping, nil
}
