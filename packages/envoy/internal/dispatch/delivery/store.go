package delivery

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// OwnerReadsDeliverySettings reads the deployment's operational configuration for authenticated
// delivery readers without exposing its server-only table to ordinary request SQL.
const OwnerReadsDeliverySettings store.OwnerRule = "read the deployment's delivery configuration"

// OwnerWritesDeliverySettings saves an authorized settings write and resets its reconcile progress.
// Both tables are server-owned operational state, not repository or pull-request content.
const OwnerWritesDeliverySettings store.OwnerRule = "save the deployment's delivery configuration"

const SettingsColumns = `deploy_repo, deploy_workflow_path, production_job_names, production_apply_step_name, pr_checks_workflow_path, population_authors, excluded_repos, staging_e2e_job_name, staging_apply_job_name, pr_checks_rollup_job_name, last_event_at, last_reconcile_at, last_error, updated_by, updated_at`

func ScanSettings(row pgx.Row) (DeliverySettings, error) {
	var settings DeliverySettings
	var updatedBy []byte
	if err := row.Scan(
		&settings.DeployRepo, &settings.DeployWorkflowPath, &settings.ProductionJobNames, &settings.ProductionApplyStepName,
		&settings.PRChecksWorkflowPath, &settings.PopulationAuthors, &settings.ExcludedRepos,
		&settings.StagingE2EJobName, &settings.StagingApplyJobName, &settings.PRChecksRollupJobName,
		&settings.LastEventAt, &settings.LastReconcileAt, &settings.LastError, &updatedBy, &settings.UpdatedAt,
	); err != nil {
		return DeliverySettings{}, err
	}
	if err := json.Unmarshal(updatedBy, &settings.UpdatedBy); err != nil {
		return DeliverySettings{}, fmt.Errorf("decode delivery settings author: %w", err)
	}
	return settings, nil
}

var ErrNoSettings = errors.New("delivery settings are not configured")

func GetSettings(ctx context.Context, q store.Queryer) (DeliverySettings, error) {
	var settings DeliverySettings
	err := store.AsOwnerIn(ctx, q, OwnerReadsDeliverySettings, func(q store.Queryer) error {
		var err error
		settings, err = ScanSettings(q.QueryRow(ctx, `select `+SettingsColumns+` from delivery_settings where singleton`))
		return err
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return DeliverySettings{}, ErrNoSettings
		}
		return DeliverySettings{}, err
	}
	return settings, nil
}

func PutSettings(ctx context.Context, pool *store.Pool, settings DeliverySettings, actor model.Actor) (DeliverySettings, error) {
	actorJSON, err := json.Marshal(actor)
	if err != nil {
		return DeliverySettings{}, fmt.Errorf("encode delivery settings author: %w", err)
	}
	populationAuthors, excludedRepos := settings.PopulationAuthors, settings.ExcludedRepos
	if populationAuthors == nil {
		populationAuthors = []string{}
	}
	if excludedRepos == nil {
		excludedRepos = []string{}
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return DeliverySettings{}, err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	var saved DeliverySettings
	err = store.AsOwner(ctx, tx, OwnerWritesDeliverySettings, func(tx pgx.Tx) error {
		var err error
		saved, err = ScanSettings(tx.QueryRow(ctx, `
		with cleared as (delete from delivery_reconcile_progress)
		insert into delivery_settings (
			singleton, deploy_repo, deploy_workflow_path, production_job_names, production_apply_step_name,
			pr_checks_workflow_path, population_authors, excluded_repos,
			staging_e2e_job_name, staging_apply_job_name, pr_checks_rollup_job_name, updated_by
		)
		values (true, $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
		on conflict (singleton) do update set
			deploy_repo = excluded.deploy_repo,
			deploy_workflow_path = excluded.deploy_workflow_path,
			production_job_names = excluded.production_job_names,
			production_apply_step_name = excluded.production_apply_step_name,
			pr_checks_workflow_path = excluded.pr_checks_workflow_path,
			population_authors = excluded.population_authors,
			excluded_repos = excluded.excluded_repos,
			staging_e2e_job_name = excluded.staging_e2e_job_name,
			staging_apply_job_name = excluded.staging_apply_job_name,
			pr_checks_rollup_job_name = excluded.pr_checks_rollup_job_name,
			last_event_at = null,
			last_reconcile_at = null,
			last_error = null,
			updated_by = excluded.updated_by,
			updated_at = now()
		returning `+SettingsColumns,
			settings.DeployRepo, settings.DeployWorkflowPath, settings.ProductionJobNames, settings.ProductionApplyStepName,
			settings.PRChecksWorkflowPath, populationAuthors, excludedRepos,
			settings.StagingE2EJobName, settings.StagingApplyJobName, settings.PRChecksRollupJobName, actorJSON,
		))
		return err
	})
	if err != nil {
		return DeliverySettings{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return DeliverySettings{}, err
	}
	return saved, nil
}

func RecordEventAt(ctx context.Context, pool *store.Pool) error {
	_, err := pool.Exec(ctx, `
		update delivery_settings set last_event_at = greatest(last_event_at, now())
		where singleton
	`)
	return err
}

func RecordReconcileSuccess(ctx context.Context, pool *store.Pool, t time.Time) error {
	_, err := pool.Exec(ctx, `update delivery_settings set last_reconcile_at = $1, last_error = null where singleton`, t)
	return err
}

func RecordReconcileError(ctx context.Context, pool *store.Pool, message string) error {
	_, err := pool.Exec(ctx, `update delivery_settings set last_error = $1 where singleton`, message)
	return err
}

func ReconcileProgressThrough(ctx context.Context, pool *store.Pool, step, scope string) (time.Time, error) {
	var through time.Time
	err := pool.QueryRow(ctx, `select through from delivery_reconcile_progress where step = $1 and scope = $2`, step, scope).Scan(&through)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	return through, nil
}

const previousRunsProgressMargin = reconcileOverlap

func previousRunsProgress(ctx context.Context, pool *store.Pool, kind DeliveryRunKind, repo, scope string, now time.Time) (time.Time, error) {
	var through, saved time.Time
	err := pool.QueryRow(ctx, `
		select p.through, s.updated_at from delivery_reconcile_progress p cross join delivery_settings s
		where p.step = $1 and p.scope = $2 and s.singleton
	`, previousRunsStep(kind), scope).Scan(&through, &saved)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	if !through.After(saved.Add(previousRunsProgressMargin)) {
		return time.Time{}, nil
	}
	floor, since := now.Add(-BackfillWindow), sinceThrough(through, now)
	if !since.After(floor) {
		return through, nil
	}
	var replaced bool
	if err := pool.QueryRow(ctx, `
		select exists (select 1 from delivery_runs r
			where r.repo = $1 and r.kind = $2 and `+runCreatedAt+` >= $3 and `+runCreatedAt+` < $4
				and exists (`+runJobRowUnderOtherProduction+`))
	`, repo, string(kind), floor, since).Scan(&replaced); err != nil {
		return time.Time{}, err
	}
	if replaced {
		return time.Time{}, nil
	}
	return through, nil
}
func RecordReconcileProgress(ctx context.Context, pool *store.Pool, step, scope string, through time.Time) error {
	_, err := pool.Exec(ctx, `
		insert into delivery_reconcile_progress (step, scope, through)
		values ($1, $2, $3)
		on conflict (step) do update set
			scope = excluded.scope,
			through = case
				when delivery_reconcile_progress.scope = excluded.scope
					then greatest(delivery_reconcile_progress.through, excluded.through)
				else excluded.through
			end,
			updated_at = now()
	`, step, scope, through)
	return err
}

type backfillProgress struct {
	through, beganAt time.Time
	found            bool
}

func readBackfillProgress(ctx context.Context, pool *store.Pool, step, scope string) (backfillProgress, error) {
	var row backfillProgress
	err := pool.QueryRow(ctx, `
		select through, began_at from delivery_reconcile_progress
		where step = $1 and scope = $2 and began_at is not null
	`, step, scope).Scan(&row.through, &row.beganAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return backfillProgress{}, nil
	}
	if err != nil {
		return backfillProgress{}, err
	}
	row.found = true
	return row, nil
}

func StartBackfillProgress(ctx context.Context, pool *store.Pool, step, scope string, through, beganAt time.Time) error {
	_, err := pool.Exec(ctx, `
		insert into delivery_reconcile_progress (step, scope, through, began_at)
		values ($1, $2, $3, $4)
		on conflict (step) do update set
			scope = excluded.scope, through = excluded.through, began_at = excluded.began_at, updated_at = now()
		where delivery_reconcile_progress.scope <> excluded.scope or delivery_reconcile_progress.began_at is null
	`, step, scope, through, beganAt)
	return err
}

func AdvanceBackfillProgress(ctx context.Context, pool *store.Pool, step, scope string, through time.Time) error {
	_, err := pool.Exec(ctx, `
		update delivery_reconcile_progress
		set through = greatest(through, $3), updated_at = now()
		where step = $1 and scope = $2 and began_at is not null
	`, step, scope, through)
	return err
}

const PullRequestColumns = `repo, number, title, url, author, created_at, merged_at, first_commit_at, merge_commit_sha, additions, deletions, rework, issue_key, sessions, partial, unfetchable_at, unfetchable_reason, updated_at, attribution_title_keys, attribution_cited_issues, attribution_branch_keys, attribution_commit_keys, attribution_body_trailer_keys, attribution_commit_trailer_keys, attribution_head_repo, attribution_title_only_keys`

func ScanPullRequest(row pgx.Row) (DeliveryPullRequest, error) {
	return scanPullRequest(row)
}

func scanPullRequest(row pgx.Row, extra ...any) (DeliveryPullRequest, error) {
	var pr DeliveryPullRequest
	var inputs AttributionInputs
	dest := []any{
		&pr.Repo, &pr.Number, &pr.Title, &pr.URL, &pr.Author, &pr.CreatedAt, &pr.MergedAt,
		&pr.FirstCommitAt, &pr.MergeCommitSHA, &pr.Additions, &pr.Deletions, &pr.Rework,
		&pr.IssueKey, &pr.Sessions, &pr.Partial, &pr.UnfetchableAt, &pr.UnfetchableReason, &pr.UpdatedAt,
		&inputs.TitleKeys, &inputs.CitedIssues, &inputs.BranchKeys, &inputs.CommitKeys,
		&inputs.BodyTrailerKeys, &inputs.CommitTrailerKeys, &inputs.HeadRepo, &inputs.TitleOnlyKeys,
	}
	if err := row.Scan(append(dest, extra...)...); err != nil {
		return DeliveryPullRequest{}, err
	}
	if inputs.TitleKeys != nil {
		pr.Attribution = &inputs
	}
	return pr, nil
}

func withPullRequestHeadLock(ctx context.Context, pool *store.Pool, repo string, number int, write func(tx pgx.Tx) error) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if err := lockHeadLinkReadOf(ctx, tx, repo, number); err != nil {
		return err
	}
	if err := write(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// rowsAheadOfDeliveries follows the member moved, the repository and number of pull requests, in the WITH list of a
// statement that reads runs. It locks their heads, their items and their runs, in that order. A run's write takes
// those before the change log's lock, but a delivery's write takes that lock before its settle changes the head and
// the item, and before a change of their keys reaches the runs. A run without a number, as of a fork's pull request,
// takes its keys from the pull requests that its commit is or was the head of.
const rowsAheadOfDeliveries = `, heads as materialized (
		select h.number from pull_request_heads h
		join moved on regexp_replace(lower(h.repo), '\.git$', '') = regexp_replace(lower(moved.repo), '\.git$', '') and h.number = moved.number
		order by h.repo, h.number for update of h
	), items as materialized (
		select i.number from pull_request_items i
		join moved on i.repo = regexp_replace(lower(moved.repo), '\.git$', '') and i.number = moved.number
		where (select count(*) from heads) is not null
		order by i.repo, i.number for update of i
	), runs as materialized (
		select r.run_id from delivery_runs r
		where (select count(*) from items) is not null and (r.repo, r.run_id) in (
			select named.repo, named.run_id from moved
			join delivery_runs named on lower(named.repo) = lower(moved.repo) and named.pr_number = moved.number
			union all
			select built.repo, built.run_id from moved
			join pull_request_item_heads head on head.repo = regexp_replace(lower(moved.repo), '\.git$', '') and head.number = moved.number
			join delivery_runs built on built.head_sha = head.head_sha and built.pr_number is null and lower(built.repo) in (head.repo, head.read_via)
		)
		order by r.repo, r.run_id for update of r
	)`

// lockRowsAheadOfDeliveries takes rowsAheadOfDeliveries for the stored deliveries among repos and numbers, before the
// caller deletes them or changes what their items are claimed by.
func lockRowsAheadOfDeliveries(ctx context.Context, tx pgx.Tx, repos []string, numbers []int) error {
	if err := store.ExecLockWait(ctx, tx, `
	with moved as materialized (
		select d.repo, d.number from unnest($1::text[], $2::int[]) given(repo, number)
		join delivery_pull_requests d on lower(d.repo) = lower(given.repo) and d.number = given.number
	)`+rowsAheadOfDeliveries+`
	select count(*) from runs`, repos, numbers); err != nil {
		return fmt.Errorf("lock the head, item and run rows of the stored pull requests: %w", err)
	}
	return nil
}

func UpsertPullRequest(ctx context.Context, pool *store.Pool, pr DeliveryPullRequest) error {
	return withPullRequestHeadLock(ctx, pool, pr.Repo, pr.Number, func(tx pgx.Tx) error {
		if claimed, err := claimEffect(ctx, tx, effectPullRequest); err != nil || !claimed {
			return err
		}
		return upsertPullRequestRow(ctx, tx, pr, false, nil)
	})
}

func upsertPullRequestRow(ctx context.Context, tx pgx.Tx, pr DeliveryPullRequest, stale bool, mergeEventAt *time.Time) error {
	sessions := pr.Sessions
	if sessions == nil {
		sessions = []string{}
	}
	var inputs [7][]string
	var headRepo *string
	if a := pr.Attribution; a != nil {
		inputs = [7][]string{nonNil(a.TitleKeys), nonNil(a.CitedIssues), nonNil(a.BranchKeys), nonNil(a.CommitKeys),
			nonNil(a.BodyTrailerKeys), nonNil(a.CommitTrailerKeys), nonNil(a.TitleOnlyKeys)}
		headRepo = a.HeadRepo
	}
	if err := lockRowsAheadOfDeliveries(ctx, tx, []string{pr.Repo}, []int{pr.Number}); err != nil {
		return err
	}
	var forgotten bool
	err := tx.QueryRow(ctx, `
		insert into delivery_pull_requests (
			repo, number, title, url, author, created_at, merged_at, first_commit_at,
			merge_commit_sha, additions, deletions, rework, issue_key, sessions, partial,
			attribution_title_keys, attribution_cited_issues, attribution_branch_keys, attribution_commit_keys,
			attribution_body_trailer_keys, attribution_commit_trailer_keys, attribution_head_repo, attribution_inputs_stale,
			attribution_title_only_keys, merge_event_at
		)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24, $25)
		on conflict (repo, number) do update set
			title = excluded.title,
			url = excluded.url,
			author = excluded.author,
			created_at = excluded.created_at,
			merged_at = excluded.merged_at,
			merge_event_at = greatest(excluded.merge_event_at, delivery_pull_requests.merge_event_at),
			first_commit_at = excluded.first_commit_at,
			merge_commit_sha = excluded.merge_commit_sha,
			additions = excluded.additions,
			deletions = excluded.deletions,
			rework = excluded.rework,
			issue_key = excluded.issue_key,
			sessions = excluded.sessions,
			partial = excluded.partial,
			attribution_title_keys = coalesce(excluded.attribution_title_keys, delivery_pull_requests.attribution_title_keys),
			attribution_cited_issues = coalesce(excluded.attribution_cited_issues, delivery_pull_requests.attribution_cited_issues),
			attribution_branch_keys = coalesce(excluded.attribution_branch_keys, delivery_pull_requests.attribution_branch_keys),
			attribution_commit_keys = coalesce(excluded.attribution_commit_keys, delivery_pull_requests.attribution_commit_keys),
			attribution_body_trailer_keys = coalesce(excluded.attribution_body_trailer_keys, delivery_pull_requests.attribution_body_trailer_keys),
			attribution_commit_trailer_keys = coalesce(excluded.attribution_commit_trailer_keys, delivery_pull_requests.attribution_commit_trailer_keys),
			attribution_head_repo = coalesce(excluded.attribution_head_repo, delivery_pull_requests.attribution_head_repo),
			attribution_title_only_keys = coalesce(excluded.attribution_title_only_keys, delivery_pull_requests.attribution_title_only_keys),
			attribution_inputs_stale = delivery_pull_requests.attribution_inputs_stale or excluded.attribution_inputs_stale,
			attribution_gone_since = case when excluded.attribution_title_keys is null then delivery_pull_requests.attribution_gone_since end,
			attribution_retry_after = case when excluded.attribution_title_keys is null then delivery_pull_requests.attribution_retry_after end,
			unfetchable_at = null,
			unfetchable_reason = null,
			updated_at = now()
		where delivery_pull_requests.partial or not excluded.partial
		returning attribution_title_only_keys is null and not attribution_inputs_stale
	`,
		pr.Repo, pr.Number, pr.Title, pr.URL, pr.Author, pr.CreatedAt, pr.MergedAt, pr.FirstCommitAt,
		pr.MergeCommitSHA, pr.Additions, pr.Deletions, pr.Rework, pr.IssueKey, sessions, pr.Partial,
		inputs[0], inputs[1], inputs[2], inputs[3], inputs[4], inputs[5], headRepo, stale, inputs[6], mergeEventAt,
	).Scan(&forgotten)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	// Beside a new title, delivery_forget_title_only_keys takes title-only keys equal to the stored ones for keys that the
	// write did not give. It does not run on a statement that sets no title.
	if forgotten && pr.Attribution != nil {
		if _, err := tx.Exec(ctx, `update delivery_pull_requests set attribution_title_only_keys = $3 where repo = $1 and number = $2`,
			pr.Repo, pr.Number, inputs[6]); err != nil {
			return err
		}
	}
	return nil
}

func nonNil(list []string) []string {
	if list == nil {
		return []string{}
	}
	return list
}

func StoreAttributionInputs(ctx context.Context, pool *store.Pool, repo string, number int, listed time.Time, inputs AttributionInputs, sessions []string) error {
	return withPullRequestHeadLock(ctx, pool, repo, number, func(tx pgx.Tx) error {
		return storeAttributionInputs(ctx, tx, repo, number, listed, inputs, sessions, "")
	})
}

func StoreGoneAttributionInputs(ctx context.Context, pool *store.Pool, repo string, number int, listed time.Time, inputs AttributionInputs, sessions []string) error {
	return withPullRequestHeadLock(ctx, pool, repo, number, func(tx pgx.Tx) error {
		if err := storeAttributionInputs(ctx, tx, repo, number, listed, inputs, sessions,
			" and not attribution_inputs_stale and attribution_title_only_keys is not null"); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, attributionGoneBackOff, repo, number, listed)
		return err
	})
}

const attributionGoneBackOff = `
	update delivery_pull_requests
	set attribution_gone_since = coalesce(attribution_gone_since, now()),
		attribution_retry_after = now() + least(interval '1 day',
			greatest(interval '15 minutes', now() - coalesce(attribution_gone_since, now())))
	where repo = $1 and number = $2 and updated_at = $3
		and (attribution_inputs_stale or attribution_title_only_keys is null)`

func storeAttributionInputs(ctx context.Context, tx pgx.Tx, repo string, number int, listed time.Time, inputs AttributionInputs, sessions []string, also string) error {
	if err := lockRowsAheadOfDeliveries(ctx, tx, []string{repo}, []int{number}); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `
		update delivery_pull_requests
		set attribution_title_keys = $3, attribution_cited_issues = $4, attribution_branch_keys = $5,
			attribution_commit_keys = $6, sessions = $7, attribution_checked_at = null,
			attribution_body_trailer_keys = $8, attribution_commit_trailer_keys = $9,
			attribution_head_repo = coalesce($11, attribution_head_repo),
			attribution_title_only_keys = $12,
			attribution_inputs_stale = false, attribution_gone_since = null, attribution_retry_after = null, updated_at = now()
		where repo = $1 and number = $2 and updated_at = $10`+also,
		repo, number, nonNil(inputs.TitleKeys), nonNil(inputs.CitedIssues), nonNil(inputs.BranchKeys),
		nonNil(inputs.CommitKeys), nonNil(sessions), nonNil(inputs.BodyTrailerKeys), nonNil(inputs.CommitTrailerKeys), listed,
		inputs.HeadRepo, nonNil(inputs.TitleOnlyKeys))
	return err
}

func ForgetAttributionInputs(ctx context.Context, pool *store.Pool, repo string, number int) error {
	err := withPullRequestHeadLock(ctx, pool, repo, number, func(tx pgx.Tx) error {
		if err := lockRowsAheadOfDeliveries(ctx, tx, []string{repo}, []int{number}); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			update delivery_pull_requests
			set attribution_inputs_stale = true, attribution_gone_since = null, attribution_retry_after = null,
				updated_at = greatest(clock_timestamp(), updated_at + interval '1 microsecond')
			where lower(repo) = lower($1) and number = $2
		`, repo, number)
		return err
	})
	if err != nil {
		return fmt.Errorf("forget the attribution inputs of %s#%d: %w", repo, number, err)
	}
	return nil
}

func ListPullRequestsWaitingAt(ctx context.Context, q store.Queryer, deployRepo string, at time.Time) ([]DeliveryPullRequest, error) {
	rows, err := q.Query(ctx, pullRequestsWaitingAtQuery, deployRepo, at, maxPullRequestsPerWindow)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	waiting := []DeliveryPullRequest{}
	for rows.Next() {
		pr, err := scanShippedPullRequest(rows)
		if err != nil {
			return nil, err
		}
		waiting = append(waiting, pr)
	}
	return waiting, rows.Err()
}

func pullRequestsWaitingAt(repo, at string) string {
	return `from delivery_pull_requests pr
		` + pullRequestShipJoin("pr") + `
		where lower(pr.repo) = lower(` + repo + `) and pr.merged_at < ` + at + ` and (ship.ship_at is null or ship.ship_at >= ` + at + `)`
}

// WindowPullRequestsSQL selects repo, number and sessions of the pull requests that a view over the window reads: each one
// merged in it, and each one of the repository waitingIn that waits at its start.
func WindowPullRequestsSQL(from, to, waitingIn string) string {
	return `select pr.repo, pr.number, pr.sessions from delivery_pull_requests pr where pr.merged_at >= ` + from + ` and pr.merged_at < ` + to + `
		union all
		select pr.repo, pr.number, pr.sessions ` + pullRequestsWaitingAt(waitingIn, from)
}

// CheckedPullRequestsSQL selects repo and number of the pull requests whose check runs ReadCIRows reads.
func CheckedPullRequestsSQL(repo, from, to string) string {
	return `select run.repo, run.pr_number as number from delivery_runs run
		where run.repo = ` + repo + ` and run.kind = '` + string(DeliveryRunKindPRChecks) + `' and run.event = '` + prChecksEvent + `'
			and run.started_at >= ` + from + ` and run.started_at < ` + to + ` and run.pr_number is not null`
}

// WindowRunsSQL selects repo and run_id of the runs of a view over the window that name no pull request, whose
// protection then follows the heads of their commit: each deploy of the repository, and each run of PR checks.
func WindowRunsSQL(repo, from, to string) string {
	of := `select run.repo, run.run_id from delivery_runs run where run.repo = ` + repo + ` and run.kind = `
	created := store.FallbackKey("run.created_at", "run.started_at")
	return of + `'deploy' and run.started_at >= ` + from + ` and run.started_at < ` + to + `
		union ` + of + `'deploy' and ` + created + ` >= ` + from + ` and ` + created + ` < ` + to + `
		union ` + of + `'` + string(DeliveryRunKindPRChecks) + `' and run.pr_number is null and run.started_at >= ` + from + ` and run.started_at < ` + to
}

var pullRequestsWaitingAtQuery = `
		select ` + PullRequestColumns + `, ` + pullRequestShipColumns + `
		` + pullRequestsWaitingAt("$1", "$2") + `
			and (` + pullRequestItemAdmissionPredicate("pr.repo", "pr.number", "select pr.repo, pr.number "+pullRequestsWaitingAt("$1", "$2")) + `)
		order by pr.merged_at, (pr.repo || '#' || pr.number) collate "C"
		limit $3`

func shippingJobs(repo, jobNames, applyStep string) string {
	return `from delivery_runs r
			join delivery_run_jobs j on j.repo = r.repo and j.run_id = r.run_id and j.name = any(` + jobNames + `)
			where r.repo = ` + repo + ` and r.kind = 'deploy' and r.head_branch = 'main' and j.conclusion in (` + passingJobConclusionsSQL + `)
				and (` + applyStep + `::text is null or j.apply_step is distinct from ` + applyStep + ` or j.apply_step_conclusion in (` + passingJobConclusionsSQL + `))`
}

func firstShipCompletion(repo, jobNames, applyStep, created string) string {
	return `select j.completed_at
			` + shippingJobs(repo, jobNames, applyStep) + `
				and j.completed_at is not null and ` + runCreatedAt + ` ` + created + `
			order by ` + runCreatedAt + `
			limit 1`
}

func DeletePullRequest(ctx context.Context, pool *store.Pool, repo string, number int) error {
	return withPullRequestHeadLock(ctx, pool, repo, number, func(tx pgx.Tx) error {
		if err := lockRowsAheadOfDeliveries(ctx, tx, []string{repo}, []int{number}); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `delete from delivery_pull_requests where repo = $1 and number = $2`, repo, number)
		return err
	})
}

func MarkPullRequestUnfetchable(ctx context.Context, pool *store.Pool, repo string, number int, reason string) error {
	_, err := pool.Exec(ctx, `
		update delivery_pull_requests
		set unfetchable_at = now(), unfetchable_reason = $3
		where repo = $1 and number = $2 and (partial or attribution_title_keys is null)
	`, repo, number, reason)
	return err
}

func CountUnfetchablePullRequests(ctx context.Context, q store.Queryer) (int, error) {
	var count int
	const unfetchable = `from delivery_pull_requests where unfetchable_at is not null`
	err := q.QueryRow(ctx, `select count(*) `+unfetchable+`
		and (`+pullRequestItemAdmissionPredicate("delivery_pull_requests.repo", "delivery_pull_requests.number", "select repo, number "+unfetchable)+`)`).Scan(&count)
	return count, err
}

func ListPartialPullRequests(ctx context.Context, pool *store.Pool) ([]DeliveryPullRequest, error) {
	return listPullRequests(ctx, pool, `
		select `+PullRequestColumns+`
		from delivery_pull_requests
		where partial and unfetchable_at is null
		order by repo, number
	`)
}

const attributionInputsUnread = `(attribution_title_keys is null or attribution_body_trailer_keys is null or attribution_head_repo is null or attribution_title_only_keys is null or attribution_inputs_stale)`

func ListUnreadAttributionPullRequests(ctx context.Context, pool *store.Pool, limit int) ([]DeliveryPullRequest, error) {
	return listPullRequests(ctx, pool, `
		select `+PullRequestColumns+`
		from delivery_pull_requests
		where `+attributionInputsUnread+` and not partial and unfetchable_at is null
			and (attribution_retry_after is null or attribution_retry_after <= now())
		order by merged_at desc nulls last, repo, number
		limit $1
	`, limit)
}

func listPullRequests(ctx context.Context, pool *store.Pool, query string, args ...any) ([]DeliveryPullRequest, error) {
	rows, err := pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	prs := []DeliveryPullRequest{}
	for rows.Next() {
		pr, err := ScanPullRequest(rows)
		if err != nil {
			return nil, err
		}
		prs = append(prs, pr)
	}
	return prs, rows.Err()
}

const RunColumns = `repo, run_id, kind, pr_number, head_sha, head_commit_at, started_at, created_at, completed_at, conclusion, url, head_branch, event, run_attempt`

var runCreatedAt = store.FallbackKey("r.created_at", "r.started_at")

func ScanRun(row pgx.Row) (DeliveryRun, error) {
	return scanRun(row)
}

func scanRun(row pgx.Row, extra ...any) (DeliveryRun, error) {
	var run DeliveryRun
	var kind string
	var conclusion *string
	dest := make([]any, 0, 14+len(extra))
	dest = append(dest,
		&run.Repo, &run.RunID, &kind, &run.PRNumber, &run.HeadSHA, &run.HeadCommitAt,
		&run.StartedAt, &run.CreatedAt, &run.CompletedAt, &conclusion, &run.URL, &run.HeadBranch, &run.Event, &run.RunAttempt,
	)
	if err := row.Scan(append(dest, extra...)...); err != nil {
		return DeliveryRun{}, err
	}
	run.Kind = DeliveryRunKind(kind)
	if conclusion != nil {
		c := DeliveryRunConclusion(*conclusion)
		run.Conclusion = &c
	}
	return run, nil
}

func UpsertRun(ctx context.Context, pool *store.Pool, run DeliveryRun) error {
	var conclusion *string
	if run.Conclusion != nil {
		c := string(*run.Conclusion)
		conclusion = &c
	}
	return appliedOnce(ctx, pool, effectRun, func(q dbWriter) error {
		_, err := q.Exec(ctx, `
		insert into delivery_runs (repo, run_id, kind, pr_number, head_sha, head_commit_at, started_at, created_at, completed_at, conclusion, url, head_branch, event, run_attempt)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
		on conflict (repo, run_id) do update set
			kind = excluded.kind,
			pr_number = excluded.pr_number,
			head_sha = excluded.head_sha,
			head_commit_at = excluded.head_commit_at,
			started_at = excluded.started_at,
			created_at = excluded.created_at,
			completed_at = excluded.completed_at,
			conclusion = excluded.conclusion,
			url = excluded.url,
			head_branch = excluded.head_branch,
			event = excluded.event,
			run_attempt = excluded.run_attempt,
			jobs_complete = delivery_runs.jobs_complete and delivery_runs.run_attempt is not distinct from excluded.run_attempt,
			jobs_complete_attempt = case when delivery_runs.run_attempt is not distinct from excluded.run_attempt
				then delivery_runs.jobs_complete_attempt end
	`, run.Repo, run.RunID, string(run.Kind), run.PRNumber, run.HeadSHA, run.HeadCommitAt, run.StartedAt, run.CreatedAt, run.CompletedAt, conclusion, run.URL, run.HeadBranch, run.Event, run.RunAttempt)
		return err
	})
}

const JobColumns = `repo, run_id, name, started_at, completed_at, conclusion, apply_step, apply_step_conclusion`

func ScanJob(row pgx.Row) (DeliveryRunJob, error) {
	var job DeliveryRunJob
	var conclusion, stepConclusion *string
	if err := row.Scan(
		&job.Repo, &job.RunID, &job.Name, &job.StartedAt, &job.CompletedAt, &conclusion,
		&job.ApplyStep, &stepConclusion,
	); err != nil {
		return DeliveryRunJob{}, err
	}
	if conclusion != nil {
		c := DeliveryJobConclusion(*conclusion)
		job.Conclusion = &c
	}
	if stepConclusion != nil {
		c := DeliveryJobConclusion(*stepConclusion)
		job.ApplyStepConclusion = &c
	}
	return job, nil
}

var ErrRunGone = errors.New("the run is not stored")

var ErrRunAttemptMoved = errors.New("the run's stored attempt is not the attempt read")

type JobsListing struct {
	afterEnd bool
	short    bool
	attempt  *int
}

func ListedWhileRunning() JobsListing { return JobsListing{} }
func ListedAfterEnd(attempt *int) JobsListing {
	return listedAfterEnd(attempt, true)
}
func listedAfterEnd(attempt *int, whole bool) JobsListing {
	return JobsListing{afterEnd: true, short: !whole, attempt: attempt}
}

const runJobsDigest = `(select sha256(convert_to(jsonb_agg(jsonb_build_array(
		j.name, extract(epoch from j.started_at), extract(epoch from j.completed_at),
		j.conclusion, j.apply_step, j.apply_step_conclusion) order by j.name collate "C")::text, 'UTF8'))
	from delivery_run_jobs j where j.repo = r.repo and j.run_id = r.run_id)`

func UpsertRunJobs(ctx context.Context, pool *store.Pool, repo string, runID int64, attempt *int, jobs []DeliveryRunJob, listing JobsListing) error {
	complete := jobsComplete(jobs)
	final := listing.afterEnd && !listing.short && complete
	type foldedJob struct {
		name                                       string
		startedAt, completedAt                     *time.Time
		conclusion, applyStep, applyStepConclusion *string
	}
	index := make(map[string]int, len(jobs))
	folded := make([]foldedJob, 0, len(jobs))
	for _, job := range jobs {
		row := foldedJob{name: job.Name, startedAt: job.StartedAt, completedAt: job.CompletedAt, applyStep: job.ApplyStep}
		if job.Conclusion != nil {
			c := string(*job.Conclusion)
			row.conclusion = &c
		}
		if job.ApplyStepConclusion != nil {
			c := string(*job.ApplyStepConclusion)
			row.applyStepConclusion = &c
		}
		i, seen := index[job.Name]
		if !seen {
			index[job.Name] = len(folded)
			folded = append(folded, row)
			continue
		}
		if folded[i].completedAt == nil || row.completedAt != nil {
			folded[i] = row
		}
	}
	slices.SortFunc(folded, func(a, b foldedJob) int { return strings.Compare(a.name, b.name) })
	names := make([]string, len(folded))
	started := make([]*time.Time, len(folded))
	completed := make([]*time.Time, len(folded))
	conclusions := make([]*string, len(folded))
	steps := make([]*string, len(folded))
	stepConclusions := make([]*string, len(folded))
	for i, row := range folded {
		names[i], started[i], completed[i], conclusions[i], steps[i], stepConclusions[i] =
			row.name, row.startedAt, row.completedAt, row.conclusion, row.applyStep, row.applyStepConclusion
	}
	var found, current, proved bool
	write := func(q dbWriter) error {
		if err := q.QueryRow(ctx, `
		with locked as materialized (
			select repo, run_id, run_attempt,
				$12 and completed_at is not null and run_attempt is not distinct from $11::integer as proves
			from delivery_runs where repo = $1 and run_id = $2 for no key update
		), read_attempt as materialized (
			select repo, run_id, proves from locked where run_attempt is not distinct from $10::integer
		), run as (
			update delivery_runs r
			set jobs_unfetchable_at = null, jobs_unfetchable_reason = null, jobs_complete = r.jobs_complete or $9,
				jobs_complete_attempt = $10::integer,
				jobs_final_attempt = case when read_attempt.proves then coalesce($11::integer, 0) else r.jobs_final_attempt end
			from read_attempt
			where r.repo = read_attempt.repo and r.run_id = read_attempt.run_id
		), job_rows as (
			insert into delivery_run_jobs (repo, run_id, name, started_at, completed_at, conclusion, apply_step, apply_step_conclusion)
			select read_attempt.repo, read_attempt.run_id, job.name, job.started_at, job.completed_at, job.conclusion, job.apply_step, job.apply_step_conclusion
			from read_attempt cross join unnest($3::text[], $4::timestamptz[], $5::timestamptz[], $6::text[], $7::text[], $8::text[])
				as job (name, started_at, completed_at, conclusion, apply_step, apply_step_conclusion)
			order by job.name collate "C"
			on conflict (repo, run_id, name) do update set
				started_at = excluded.started_at,
				completed_at = excluded.completed_at,
				conclusion = excluded.conclusion,
				apply_step = excluded.apply_step,
				apply_step_conclusion = excluded.apply_step_conclusion
			where delivery_run_jobs.completed_at is null or excluded.completed_at is not null
		)
		select exists (select 1 from locked), exists (select 1 from read_attempt), coalesce((select proves from read_attempt), false)
	`, repo, runID, names, started, completed, conclusions, steps, stepConclusions, complete, attempt, listing.attempt, final).Scan(&found, &current, &proved); err != nil {
			return fmt.Errorf("write the jobs of run %d: %w", runID, err)
		}
		if !found {
			return fmt.Errorf("write the jobs of run %d of %s: %w", runID, repo, ErrRunGone)
		}
		if !current {
			return fmt.Errorf("write the jobs of attempt %s of run %d of %s: %w", attemptText(attempt), runID, repo, ErrRunAttemptMoved)
		}
		return nil
	}
	if !final {
		return appliedOnce(ctx, pool, effectRunJobs, write)
	}
	return appliedInTx(ctx, pool, effectRunJobs, func(q dbWriter) error {
		if err := write(q); err != nil || !proved {
			return err
		}
		if _, err := q.Exec(ctx, `update delivery_runs r set jobs_final_digest = `+runJobsDigest+`
			where r.repo = $1 and r.run_id = $2`, repo, runID); err != nil {
			return fmt.Errorf("record the digest of the jobs of run %d: %w", runID, err)
		}
		return nil
	})
}

func attemptText(attempt *int) string {
	if attempt == nil {
		return "unknown"
	}
	return strconv.Itoa(*attempt)
}

func jobsComplete(jobs []DeliveryRunJob) bool {
	if len(jobs) == 0 {
		return false
	}
	for _, job := range jobs {
		if jobUnfinished(job) {
			return false
		}
	}
	return true
}

func jobUnfinished(job DeliveryRunJob) bool {
	return job.CompletedAt == nil && job.Conclusion == nil
}

func RunTracked(ctx context.Context, q store.Queryer, repo string, runID int64) (bool, error) {
	var tracked bool
	err := q.QueryRow(ctx, `select exists(select 1 from delivery_runs where repo = $1 and run_id = $2)`, repo, runID).Scan(&tracked)
	return tracked, err
}

func StoredRunAttempt(ctx context.Context, q store.Queryer, repo string, runID int64) (*int, error) {
	var attempt *int
	err := q.QueryRow(ctx, `select run_attempt from delivery_runs where repo = $1 and run_id = $2`, repo, runID).Scan(&attempt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("read the attempt of run %d of %s: %w", runID, repo, ErrRunGone)
	}
	return attempt, err
}

func MarkRunJobsUnfetchable(ctx context.Context, pool *store.Pool, repo string, runID int64, reason string) error {
	_, err := pool.Exec(ctx, `
		update delivery_runs
		set jobs_unfetchable_at = now(), jobs_unfetchable_reason = $3
		where repo = $1 and run_id = $2
			and not exists (select 1 from delivery_run_jobs where repo = $1 and run_id = $2)
	`, repo, runID, reason)
	return err
}

func ListRunIDsSkippingJobs(ctx context.Context, pool *store.Pool, repo string, runs []FetchedRun) (map[int64]bool, error) {
	ids := make([]int64, 0, len(runs))
	attempts := make([]*int, 0, len(runs))
	for _, run := range runs {
		if run.CompletedAt != nil {
			ids, attempts = append(ids, run.RunID), append(attempts, run.RunAttempt)
		}
	}
	skip := make(map[int64]bool, len(ids))
	if len(ids) == 0 {
		return skip, nil
	}
	rows, err := pool.Query(ctx, `
		select r.run_id
		from unnest($2::bigint[], $3::integer[]) as listed (run_id, attempt)
		join delivery_runs r on r.repo = $1 and r.run_id = listed.run_id
		where r.jobs_unfetchable_at is not null
			or (r.jobs_final_attempt = coalesce(listed.attempt, 0) and r.run_attempt is not distinct from listed.attempt
				and r.jobs_final_digest is not null and r.jobs_final_digest = `+runJobsDigest+`
				and not exists (`+runJobRowUnderOtherProduction+`))
	`, repo, ids, attempts)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		skip[id] = true
	}
	return skip, rows.Err()
}

const runJobRowUnderOtherProduction = `select 1 from delivery_run_jobs j cross join delivery_settings s
	where s.singleton and j.repo = r.repo and j.run_id = r.run_id
		and j.apply_step is distinct from case when j.name = any(s.production_job_names) then s.production_apply_step_name end`

func ListRunJobs(ctx context.Context, pool *store.Pool, repo string, runID int64) ([]DeliveryRunJob, error) {
	rows, err := pool.Query(ctx, `select `+JobColumns+` from delivery_run_jobs where repo = $1 and run_id = $2`, repo, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	jobs := []DeliveryRunJob{}
	for rows.Next() {
		job, err := ScanJob(rows)
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, job)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	slices.SortFunc(jobs, compareRunJobs)
	return jobs, nil
}

const runJobsNamedForRunsQuery = `select ` + JobColumns + ` from delivery_run_jobs where repo = $1 and run_id = any($2) and name = any($3)`

var (
	passingJobConclusionsSQL = jobConclusionLiterals(cievidence.ClassPass)
	failingJobConclusionsSQL = jobConclusionLiterals(cievidence.ClassFail)
)

func jobConclusionLiterals(class cievidence.ConclusionClass) string {
	conclusions := make([]string, 0, len(DeliveryJobConclusions))
	for _, conclusion := range DeliveryJobConclusions {
		if cievidence.Conclusion(conclusion).Class() == class {
			conclusions = append(conclusions, string(conclusion))
		}
	}
	return store.QuoteLiterals(conclusions)
}

var runJobsFailedForRunsQuery = `select ` + JobColumns + ` from delivery_run_jobs where repo = $1 and run_id = any($2) and conclusion in (` + failingJobConclusionsSQL + `) and name <> all($3)`

const everyRunJobForRunsQuery = `select ` + JobColumns + ` from delivery_run_jobs where repo = $1 and run_id = any($2)`

func ListRunJobsForRuns(ctx context.Context, q store.Queryer, repo string, runIDs []int64, names []string) (map[int64][]DeliveryRunJob, error) {
	if len(names) == 0 {
		return make(map[int64][]DeliveryRunJob), nil
	}
	return runJobsByRun(ctx, q, runIDs, runJobsNamedForRunsQuery, repo, runIDs, names)
}

func listRunJobsFailedForRuns(ctx context.Context, q store.Queryer, repo string, runIDs []int64, names []string) (map[int64][]DeliveryRunJob, error) {
	return runJobsByRun(ctx, q, runIDs, runJobsFailedForRunsQuery, repo, runIDs, nonNil(names))
}

func namedAndFailedJobs(runs []DeliveryRun, named, failed map[int64][]DeliveryRunJob) map[int64][]DeliveryRunJob {
	jobs := make(map[int64][]DeliveryRunJob, len(runs))
	for _, run := range runs {
		id := run.RunID
		own, failedOwn := named[id], failed[id]
		switch {
		case len(failedOwn) == 0 && len(own) == 0:
			continue
		case len(failedOwn) == 0:
			jobs[id] = own
		case len(own) == 0:
			jobs[id] = failedOwn
		default:
			both := slices.Concat(own, failedOwn)
			slices.SortFunc(both, compareRunJobs)
			jobs[id] = both
		}
	}
	return jobs
}

func listEveryRunJobForRuns(ctx context.Context, q store.Queryer, repo string, runIDs []int64) (map[int64][]DeliveryRunJob, error) {
	return runJobsByRun(ctx, q, runIDs, everyRunJobForRunsQuery, repo, runIDs)
}

func runJobsByRun(ctx context.Context, q store.Queryer, runIDs []int64, query string, arguments ...any) (map[int64][]DeliveryRunJob, error) {
	if len(runIDs) == 0 {
		return make(map[int64][]DeliveryRunJob), nil
	}
	return collectJobsByRun(ctx, q, len(runIDs), query, arguments...)
}

func collectJobsByRun(ctx context.Context, q store.Queryer, runs int, query string, arguments ...any) (map[int64][]DeliveryRunJob, error) {
	byRun := make(map[int64][]DeliveryRunJob, runs)
	rows, err := q.Query(ctx, query, arguments...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		job, err := ScanJob(rows)
		if err != nil {
			return nil, err
		}
		byRun[job.RunID] = append(byRun[job.RunID], job)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, jobs := range byRun {
		slices.SortFunc(jobs, compareRunJobs)
	}
	return byRun, nil
}

const maxRunsPerWindow = 50_000

func listRuns(ctx context.Context, q store.Queryer, repo string, kind DeliveryRunKind, branch string, since time.Time) ([]DeliveryRun, error) {
	rows, err := q.Query(ctx, `
		select `+RunColumns+`
		from delivery_runs r
		where r.repo = $1 and r.kind = $2 and `+runCreatedAt+` >= $3 and ($4 = '' or r.head_branch = $4)
		order by `+runCreatedAt+`, r.run_id
		limit $5
	`, repo, string(kind), since, branch, maxRunsPerWindow)
	if err != nil {
		return nil, err
	}
	return collectRuns(rows)
}

var windowApplyRunsCreated = applyRunsCreated("$2", "$3")

// applyRunsCreated takes the end from a select of its own, since a policy keeps a comparison with COALESCE out of the index,
// whatever it is over.
func applyRunsCreated(start, end string) string {
	return runCreatedAt + ` >= ` + start + ` and ` + runCreatedAt + ` <= (select coalesce((
			` + firstShipCompletion("$1", "$4", "$5", ">= "+end) + `
		), 'infinity'))`
}

var windowApplyRunsWhere = `r.repo = $1 and r.kind = 'deploy' and r.head_branch = 'main' and ` + windowApplyRunsCreated

var windowApplyRunsQuery = `
		select ` + RunColumns + `, true, false
		from delivery_runs r
		where ` + windowApplyRunsWhere + `
		order by ` + runCreatedAt + `, r.run_id
		limit $6`

var windowRunsQuery = `
		select ` + RunColumns + `, applies, started from (
			select ` + RunColumns + `, true as applies, r.started_at >= $2 and r.started_at < $3 as started
			from delivery_runs r
			where ` + windowApplyRunsWhere + `
			union all
			select ` + RunColumns + `, ` + runCreatedAt + ` >= $2, true
			from delivery_runs r
			where r.repo = $1 and r.kind = 'deploy' and r.head_branch = 'main' and r.started_at >= $2 and r.started_at < $3
				and not (` + windowApplyRunsCreated + `)
		) r
		order by ` + runCreatedAt + `, r.run_id
		limit $6`

func listWindowRuns(ctx context.Context, q store.Queryer, repo string, production Production, from, to time.Time, started bool) (windowRuns, error) {
	query := windowApplyRunsQuery
	if started {
		query = windowRunsQuery
	}
	rows, err := q.Query(ctx, query, repo, from, to, production.JobNames, production.ApplyStep, maxRunsPerWindow)
	if err != nil {
		return windowRuns{}, err
	}
	defer rows.Close()
	listed := windowRuns{apply: []DeliveryRun{}, started: []DeliveryRun{}}
	for rows.Next() {
		var applies, inWindow bool
		run, err := scanRun(rows, &applies, &inWindow)
		if err != nil {
			return windowRuns{}, err
		}
		listed.ids = append(listed.ids, run.RunID)
		if applies {
			listed.apply = append(listed.apply, run)
		}
		if inWindow {
			listed.started = append(listed.started, run)
		}
	}
	if err := rows.Err(); err != nil {
		return windowRuns{}, err
	}
	slices.SortFunc(listed.started, func(a, b DeliveryRun) int {
		return cmp.Or(a.StartedAt.Compare(b.StartedAt), cmp.Compare(a.RunID, b.RunID))
	})
	return listed, nil
}

type windowRuns struct {
	apply, started []DeliveryRun
	ids            []int64
}

func listRunsStartedIn(ctx context.Context, q store.Queryer, repo string, kind DeliveryRunKind, branch, event string, from, to time.Time) ([]DeliveryRun, error) {
	rows, err := q.Query(ctx, `
		select `+RunColumns+`
		from delivery_runs
		where repo = $1 and kind = $2 and started_at >= $3 and started_at < $4
			and ($5 = '' or head_branch = $5) and ($6 = '' or event = $6)
		order by started_at, run_id
		limit $7
	`, repo, string(kind), from, to, branch, event, maxRunsPerWindow)
	if err != nil {
		return nil, err
	}
	return collectRuns(rows)
}

const deployRunsOnMain = `from delivery_runs where repo = $1 and kind = 'deploy' and head_branch = 'main'`

func listDeployRunsOnMain(ctx context.Context, pool *store.Pool, repo string) ([]DeliveryRun, error) {
	rows, err := pool.Query(ctx, `select `+RunColumns+` `+deployRunsOnMain+` order by started_at, run_id`, repo)
	if err != nil {
		return nil, err
	}
	return collectRuns(rows)
}

func listDeployRunJobsOnMain(ctx context.Context, pool *store.Pool, repo string, names []string) (map[int64][]DeliveryRunJob, error) {
	if len(names) == 0 {
		return make(map[int64][]DeliveryRunJob), nil
	}
	return collectJobsByRun(ctx, pool, 0, `select `+JobColumns+` from delivery_run_jobs
		where repo = $1 and name = any($2) and run_id in (select run_id `+deployRunsOnMain+`)`, repo, names)
}

func collectRuns(rows pgx.Rows) ([]DeliveryRun, error) {
	defer rows.Close()
	runs := []DeliveryRun{}
	for rows.Next() {
		run, err := ScanRun(rows)
		if err != nil {
			return nil, err
		}
		runs = append(runs, run)
	}
	return runs, rows.Err()
}

func runIDsOf(runs []DeliveryRun) []int64 {
	ids := make([]int64, len(runs))
	for i, run := range runs {
		ids[i] = run.RunID
	}
	return ids
}

type RunsWithJobs struct {
	Runs []DeliveryRun
	Jobs map[int64][]DeliveryRunJob
}

func listRunsWithJobsStartedIn(ctx context.Context, q store.Queryer, repo string, kind DeliveryRunKind, branch, event string, from, to time.Time, names []string) (RunsWithJobs, error) {
	return runsWithJobsStartedIn(ctx, q, repo, kind, branch, event, from, to, func(runIDs []int64) (map[int64][]DeliveryRunJob, error) {
		return ListRunJobsForRuns(ctx, q, repo, runIDs, names)
	})
}

func listRunsWithEveryJobStartedIn(ctx context.Context, q store.Queryer, repo string, kind DeliveryRunKind, branch, event string, from, to time.Time) (RunsWithJobs, error) {
	return runsWithJobsStartedIn(ctx, q, repo, kind, branch, event, from, to, func(runIDs []int64) (map[int64][]DeliveryRunJob, error) {
		return listEveryRunJobForRuns(ctx, q, repo, runIDs)
	})
}

func runsWithJobsStartedIn(ctx context.Context, q store.Queryer, repo string, kind DeliveryRunKind, branch, event string, from, to time.Time, jobs func(runIDs []int64) (map[int64][]DeliveryRunJob, error)) (RunsWithJobs, error) {
	runs, err := listRunsStartedIn(ctx, q, repo, kind, branch, event, from, to)
	if err != nil {
		return RunsWithJobs{}, err
	}
	byRun, err := jobs(runIDsOf(runs))
	if err != nil {
		return RunsWithJobs{}, err
	}
	return RunsWithJobs{Runs: runs, Jobs: byRun}, nil
}

const maxPullRequestsPerWindow = 50_000

var pullRequestsInWindowQuery = `
		select ` + PullRequestColumns + `, ` + pullRequestShipColumns + `
		from delivery_pull_requests ` + pullRequestShipJoin("delivery_pull_requests") + `
		where merged_at >= $1 and merged_at < $2
			and (` + pullRequestItemAdmissionPredicate("delivery_pull_requests.repo", "delivery_pull_requests.number",
	"select repo, number from delivery_pull_requests where merged_at >= $1 and merged_at < $2") + `)
		order by merged_at, (repo || '#' || number) collate "C"
		limit $3`

func ListPullRequestsInWindow(ctx context.Context, q store.Queryer, from, to time.Time) ([]DeliveryPullRequest, error) {
	rows, err := q.Query(ctx, pullRequestsInWindowQuery, from, to, maxPullRequestsPerWindow)
	return scanPullRequests(rows, err)
}

func scanPullRequests(rows pgx.Rows, err error) ([]DeliveryPullRequest, error) {
	if err != nil {
		return nil, err
	}
	return collectPullRequests(rows)
}

func listPullRequestsMergedBefore(ctx context.Context, pool *store.Pool, to time.Time) ([]DeliveryPullRequest, error) {
	rows, err := pool.Query(ctx, `
		select `+PullRequestColumns+`, `+pullRequestShipColumns+`
		from delivery_pull_requests `+pullRequestShipJoin("delivery_pull_requests")+`
		where merged_at < $1
		order by merged_at, (repo || '#' || number) collate "C"
	`, to)
	if err != nil {
		return nil, err
	}
	return collectPullRequests(rows)
}

func collectPullRequests(rows pgx.Rows) ([]DeliveryPullRequest, error) {
	defer rows.Close()
	prs := []DeliveryPullRequest{}
	for rows.Next() {
		pr, err := scanShippedPullRequest(rows)
		if err != nil {
			return nil, err
		}
		prs = append(prs, pr)
	}
	return prs, rows.Err()
}

var openP0KeysQuery = openP0Descent + `select key from p0 where ` + openP0Rule

func OpenP0Keys(ctx context.Context, pool *store.Pool) (map[string]struct{}, error) {
	rows, err := pool.Query(ctx, openP0KeysQuery)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	keys := map[string]struct{}{}
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, err
		}
		keys[key] = struct{}{}
	}
	return keys, rows.Err()
}

func IssueAncestors(ctx context.Context, q store.Queryer, keys []string, maxDepth int) (map[string]struct{}, error) {
	ancestors := map[string]struct{}{}
	if len(keys) == 0 {
		return ancestors, nil
	}
	rows, err := q.Query(ctx, `
		with recursive chain(key, parent_key, project_key, depth) as (
			select key, parent_key, project_key, 0 from issues where key = any($1)
			union
			select p.key, p.parent_key, c.project_key, c.depth + 1
			from chain c join issues p on p.key = c.parent_key and p.project_key = c.project_key
			where c.depth < $2
		)
		select distinct key from chain where depth > 0
	`, keys, maxDepth)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, err
		}
		ancestors[key] = struct{}{}
	}
	return ancestors, rows.Err()
}
