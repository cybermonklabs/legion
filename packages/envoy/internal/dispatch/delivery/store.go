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
	settings, err := ScanSettings(q.QueryRow(ctx, `select `+SettingsColumns+` from delivery_settings where singleton`))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return DeliverySettings{}, ErrNoSettings
		}
		return DeliverySettings{}, err
	}
	return settings, nil
}

// PutSettings saves the delivery settings, clears the progress the five-minute PR-checks listing of
// the release before recorded (which the PR-checks catch-up still reads, runsStepSince), and, on the
// first save of a repository, queues the import of its PR-checks history: the BackfillWindow before
// the save, as one range of delivery_check_history marked automatic. Every later save of that
// repository, whatever it changes, queues nothing (the unique index on its automatic range), so a
// save never restarts or widens an import (Reconcile.backfillChecksRuns).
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
	return ScanSettings(pool.QueryRow(ctx, `
		with cleared as (delete from delivery_reconcile_progress), saved as (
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
		returning `+SettingsColumns+`
		), queued as (
			insert into delivery_check_history (repo, workflow_path, starts_at, ends_at, through, automatic)
			select deploy_repo, pr_checks_workflow_path,
				date_trunc('second', updated_at) - $12::interval, date_trunc('second', updated_at),
				date_trunc('second', updated_at) - $12::interval, true
			from saved
			where not exists (
				select 1 from delivery_check_history history
				where history.automatic and lower(history.repo) = lower(saved.deploy_repo))
			on conflict do nothing
		)
		select `+SettingsColumns+` from saved`,
		settings.DeployRepo, settings.DeployWorkflowPath, settings.ProductionJobNames, settings.ProductionApplyStepName,
		settings.PRChecksWorkflowPath, populationAuthors, excludedRepos,
		settings.StagingE2EJobName, settings.StagingApplyJobName, settings.PRChecksRollupJobName, actorJSON,
		BackfillWindow,
	))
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

func UpsertPullRequest(ctx context.Context, pool *store.Pool, pr DeliveryPullRequest) error {
	return appliedOnce(ctx, pool, effectPullRequest, func(q dbWriter) error {
		return upsertPullRequestRow(ctx, q, pr, false, nil)
	})
}

func upsertPullRequestRow(ctx context.Context, q dbWriter, pr DeliveryPullRequest, stale bool, mergeEventAt *time.Time) error {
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
	_, err := q.Exec(ctx, `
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
	`,
		pr.Repo, pr.Number, pr.Title, pr.URL, pr.Author, pr.CreatedAt, pr.MergedAt, pr.FirstCommitAt,
		pr.MergeCommitSHA, pr.Additions, pr.Deletions, pr.Rework, pr.IssueKey, sessions, pr.Partial,
		inputs[0], inputs[1], inputs[2], inputs[3], inputs[4], inputs[5], headRepo, stale, inputs[6], mergeEventAt,
	)
	return err
}

func nonNil(list []string) []string {
	if list == nil {
		return []string{}
	}
	return list
}

func StoreAttributionInputs(ctx context.Context, pool *store.Pool, repo string, number int, listed time.Time, inputs AttributionInputs, sessions []string) error {
	return storeAttributionInputs(ctx, pool, repo, number, listed, inputs, sessions, "")
}

func StoreGoneAttributionInputs(ctx context.Context, pool *store.Pool, repo string, number int, listed time.Time, inputs AttributionInputs, sessions []string) error {
	if err := storeAttributionInputs(ctx, pool, repo, number, listed, inputs, sessions,
		" and not attribution_inputs_stale and attribution_title_only_keys is not null"); err != nil {
		return err
	}
	_, err := pool.Exec(ctx, attributionGoneBackOff, repo, number, listed)
	return err
}

const attributionGoneBackOff = `
	update delivery_pull_requests
	set attribution_gone_since = coalesce(attribution_gone_since, now()),
		attribution_retry_after = now() + least(interval '1 day',
			greatest(interval '15 minutes', now() - coalesce(attribution_gone_since, now())))
	where repo = $1 and number = $2 and updated_at = $3
		and (attribution_inputs_stale or attribution_title_only_keys is null)`

func storeAttributionInputs(ctx context.Context, pool *store.Pool, repo string, number int, listed time.Time, inputs AttributionInputs, sessions []string, also string) error {
	_, err := pool.Exec(ctx, `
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
	_, err := pool.Exec(ctx, `
		update delivery_pull_requests
		set attribution_inputs_stale = true, attribution_gone_since = null, attribution_retry_after = null,
			updated_at = greatest(clock_timestamp(), updated_at + interval '1 microsecond')
		where lower(repo) = lower($1) and number = $2
	`, repo, number)
	if err != nil {
		return fmt.Errorf("forget the attribution inputs of %s#%d: %w", repo, number, err)
	}
	return nil
}

func ListPullRequestsWaitingAt(ctx context.Context, pool *store.Pool, deployRepo string, at time.Time) ([]DeliveryPullRequest, error) {
	rows, err := pool.Query(ctx, pullRequestsWaitingAtQuery, deployRepo, at, maxPullRequestsPerWindow)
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

var pullRequestsWaitingAtQuery = `
		select ` + PullRequestColumns + `, ` + pullRequestShipColumns + `
		from delivery_pull_requests pr
		` + pullRequestShipJoin("pr") + `
		where lower(pr.repo) = lower($1) and pr.merged_at < $2 and (ship.ship_at is null or ship.ship_at >= $2)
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
	_, err := pool.Exec(ctx, `delete from delivery_pull_requests where repo = $1 and number = $2`, repo, number)
	return err
}

func MarkPullRequestUnfetchable(ctx context.Context, pool *store.Pool, repo string, number int, reason string) error {
	_, err := pool.Exec(ctx, `
		update delivery_pull_requests
		set unfetchable_at = now(), unfetchable_reason = $3
		where repo = $1 and number = $2 and (partial or attribution_title_keys is null)
	`, repo, number, reason)
	return err
}

func CountUnfetchablePullRequests(ctx context.Context, pool *store.Pool) (int, error) {
	var count int
	err := pool.QueryRow(ctx, `select count(*) from delivery_pull_requests where unfetchable_at is not null`).Scan(&count)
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

const runCreatedAt = `coalesce(r.created_at, r.started_at)`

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

// UpsertRun writes run's row of delivery_runs whatever the row holds, and the delivery_run_attempts
// row of its attempt. This release writes a deploy run through upsertRunNotOlder, and a PR-checks
// run, from its envelope, a history listing or the catch-up's read, through upsertCheckRun; the
// release before writes every run through runNotOlder, and the release before that as UpsertRun
// does, with no guard. Which write wins each fact of the row while they write it:
//
//   - run_attempt and the other run facts (times, head, pull request, event, url, branch, and the
//     delivery_run_attempts row): this release writes a deploy run only where Dispatch holds no
//     attempt or a lower one, or the same attempt not completed, or completed no later
//     (runNotOlder), and a PR-checks run only where its snapshot is newer than the row
//     (checkRunNewer), so none of its writes lowers a row. On a pr_checks row the database trigger
//     delivery_runs_keep_newer_check_run (migration 20261225134027) also refuses the writes of the
//     releases before that lower the attempt, clear the stored attempt's completion, or put another
//     snapshot of the stored attempt over one an ordered write stored, unless it completes that
//     attempt.
//   - completed_at and conclusion: within one attempt no write of this release, and on a pr_checks
//     row no write at all, replaces a completion with a running snapshot. A relayed completion is
//     logged as accepted only where this release's own ordered write stored it, never from a read
//     of the row.
//   - run_status and run_updated_at: written by upsertCheckRun alone. The releases before never
//     name them; the trigger clears them where such a release's write is kept over an ordered row,
//     so the next ordered write compares with the stored completion alone.
//   - kind: every release sets it from the settings match, the deploy workflow winning where one
//     workflow is both, so none undoes another.
//   - created_at and head_commit_at: a PR-checks envelope of a listener older than the relay of
//     PR-checks runs names neither. Its write keeps the row's value of each time it lacks, and only
//     an insert takes the fallback checksRunFromPayload gives it.
//   - workflow_path: GitHub's path for the run, which never changes; a write that names none, and
//     every update of a release that never names the column, keep it.
//   - jobs_complete and jobs_complete_attempt: every release keeps them only while the attempt stays.
func UpsertRun(ctx context.Context, pool *store.Pool, run DeliveryRun) error {
	_, err := upsertRun(ctx, pool, run, nil, "")
	return err
}

var runNotOlder = `
		where delivery_runs.run_attempt is null
			or (excluded.run_attempt is not null and (excluded.run_attempt > delivery_runs.run_attempt
				or (excluded.run_attempt = delivery_runs.run_attempt
					and (delivery_runs.completed_at is null
						or (excluded.completed_at is not null and excluded.completed_at >= delivery_runs.completed_at)))))`

func upsertRunNotOlder(ctx context.Context, db windowDB, run DeliveryRun) (bool, error) {
	return upsertRun(ctx, db, run, nil, runNotOlder)
}

type runOrder struct {
	status    *string
	updatedAt *time.Time
}

func upsertRun(ctx context.Context, db windowDB, run DeliveryRun, order *runOrder, guard string) (bool, error) {
	var conclusion *string
	if run.Conclusion != nil {
		c := string(*run.Conclusion)
		conclusion = &c
	}
	arguments := []any{run.Repo, run.RunID, string(run.Kind), run.PRNumber, run.HeadSHA, run.HeadCommitAt, run.StartedAt, run.CreatedAt,
		run.CompletedAt, conclusion, run.URL, run.HeadBranch, run.Event, run.RunAttempt, run.WorkflowPath}
	orderColumns, orderValues, orderSet := "", "", ""
	createdAt, headCommitAt := "excluded.created_at", "excluded.head_commit_at"
	if run.keepCreatedAt {
		createdAt = "coalesce(delivery_runs.created_at, excluded.created_at)"
	}
	if run.keepHeadCommitAt {
		headCommitAt = "delivery_runs.head_commit_at"
	}
	if order != nil {
		orderColumns, orderValues = ", run_status, run_updated_at", ", $16, $17"
		orderSet = `
			run_status = excluded.run_status,
			run_updated_at = excluded.run_updated_at,`
		arguments = append(arguments, order.status, order.updatedAt)
	}
	written := false
	err := appliedOnce(ctx, db, effectRun, func(q dbWriter) error {
		tag, err := q.Exec(ctx, `
		insert into delivery_runs (repo, run_id, kind, pr_number, head_sha, head_commit_at, started_at, created_at, completed_at, conclusion, url, head_branch, event, run_attempt, workflow_path`+orderColumns+`)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15`+orderValues+`)
		on conflict (repo, run_id) do update set
			kind = excluded.kind,
			pr_number = excluded.pr_number,
			head_sha = excluded.head_sha,
			head_commit_at = `+headCommitAt+`,
			started_at = excluded.started_at,
			created_at = `+createdAt+`,
			completed_at = excluded.completed_at,
			conclusion = excluded.conclusion,
			url = excluded.url,
			head_branch = excluded.head_branch,
			event = excluded.event,
			run_attempt = excluded.run_attempt,`+orderSet+`
			workflow_path = coalesce(excluded.workflow_path, delivery_runs.workflow_path),
			jobs_complete = delivery_runs.jobs_complete and delivery_runs.run_attempt is not distinct from excluded.run_attempt,
			jobs_complete_attempt = case when delivery_runs.run_attempt is not distinct from excluded.run_attempt
				then delivery_runs.jobs_complete_attempt end`+guard, arguments...)
		if err != nil {
			return err
		}
		written = tag.RowsAffected() == 1
		if !written || run.RunAttempt == nil || run.AttemptStartedAt == nil {
			return nil
		}
		_, err = q.Exec(ctx, `insert into delivery_run_attempts as a (repo, run_id, attempt, started_at) values ($1, $2, $3, $4)
			on conflict (repo, run_id, attempt) do update set
				started_at = coalesce(a.started_at, excluded.started_at),
				conflicted = a.conflicted or (a.read_at is null and a.started_at is not null)
			where a.started_at is distinct from excluded.started_at`,
			run.Repo, run.RunID, *run.RunAttempt, *run.AttemptStartedAt)
		return err
	})
	return written, err
}

type runStored struct {
	jobsDue, accepted bool
}

func storedAttemptCompleted(ctx context.Context, q dbWriter, run DeliveryRun) (bool, error) {
	var completed bool
	err := q.QueryRow(ctx, `select run_attempt is not distinct from $3::integer and completed_at is not null
		from delivery_runs where repo = $1 and run_id = $2`, run.Repo, run.RunID, run.RunAttempt).Scan(&completed)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return completed, err
}

func storeRunNotOlder(ctx context.Context, db windowDB, run DeliveryRun) (runStored, error) {
	written, err := upsertRunNotOlder(ctx, db, run)
	return storedAfterWrite(ctx, db, run, written, err)
}

func storedAfterWrite(ctx context.Context, db windowDB, run DeliveryRun, written bool, err error) (runStored, error) {
	if err != nil {
		return runStored{}, fmt.Errorf("upsert run %d: %w", run.RunID, err)
	}
	if run.CompletedAt == nil {
		return runStored{}, nil
	}
	if written {
		return runStored{jobsDue: true, accepted: true}, nil
	}
	jobsDue, err := storedAttemptCompleted(ctx, db, run)
	if err != nil {
		return runStored{}, fmt.Errorf("read the stored attempt of run %d: %w", run.RunID, err)
	}
	return runStored{jobsDue: jobsDue}, nil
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

var errJobsNotProved = errors.New("the numbered jobs read proves no completed attempt that Dispatch holds")

type JobsListing struct {
	afterEnd bool
	short    bool
	attempt  *int
	numbered bool
}

func ListedWhileRunning() JobsListing { return JobsListing{} }
func ListedAfterEnd(attempt *int) JobsListing {
	return listedAfterEnd(attempt, true)
}
func listedAfterEnd(attempt *int, whole bool) JobsListing {
	return JobsListing{afterEnd: true, short: !whole, attempt: attempt}
}
func listedNumbered(attempt int) JobsListing {
	return JobsListing{afterEnd: true, attempt: &attempt, numbered: true}
}

const runJobsDigest = `(select sha256(convert_to(jsonb_agg(jsonb_build_array(
		j.name, extract(epoch from j.started_at), extract(epoch from j.completed_at),
		j.conclusion, j.apply_step, j.apply_step_conclusion) order by j.name collate "C")::text, 'UTF8'))
	from delivery_run_jobs j where j.repo = r.repo and j.run_id = r.run_id)`

// UpsertRunJobs writes jobs, read from GitHub for attempt, as the job rows of run runID of repo,
// under the run's row lock and only where the stored attempt is attempt (ErrRunAttemptMoved
// otherwise), and clears the run's jobs-unfetchable mark, the columns of this release's mark among
// them. Which write wins each fact it writes while both releases write it:
//
//   - Job rows (delivery_run_jobs, by name, with no attempt): the latest write for the stored
//     attempt; a finished row is never replaced by an unfinished one. The previous release reads
//     the latest attempt's listing, which can hold a later attempt's jobs; this release reads the
//     stored attempt's numbered listing wherever GitHub names the attempt.
//   - jobs_final_attempt and jobs_final_digest: both releases write them by the same statement,
//     from a whole listing taken after the run ended, every job finished, of the completed stored
//     attempt. A proof skips a read (ListRunIDsSkippingJobs) only while its attempt is the stored
//     one and its digest is the digest of the rows stored now, so after either release writes other
//     rows the proof refuses until a proof is written again.
//   - jobs_complete and jobs_complete_attempt: both releases write them by the same rule.
//
// A numbered listing that proves no completed stored attempt writes nothing (errJobsNotProved).
func UpsertRunJobs(ctx context.Context, pool *store.Pool, repo string, runID int64, attempt *int, jobs []DeliveryRunJob, listing JobsListing) error {
	return upsertRunJobs(ctx, pool, repo, runID, attempt, jobs, listing)
}

func upsertRunJobs(ctx context.Context, db windowDB, repo string, runID int64, attempt *int, jobs []DeliveryRunJob, listing JobsListing) error {
	complete := jobsComplete(jobs)
	final := listing.afterEnd && !listing.short && complete
	if listing.numbered && !final {
		return fmt.Errorf("the jobs of attempt %s of run %d of %s are not all finished: %w", attemptText(attempt), runID, repo, errJobsNotProved)
	}
	observed, err := observationsOf(jobs)
	if err != nil {
		return fmt.Errorf("write the jobs of run %d: %w", runID, err)
	}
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
	current, proved := true, false
	write := func(q dbWriter) error {
		var found bool
		if err := q.QueryRow(ctx, `
		with locked as materialized (
			select repo, run_id, kind, run_attempt,
				$12 and completed_at is not null and run_attempt is not distinct from $11::integer as proves
			from delivery_runs where repo = $1 and run_id = $2 for no key update
		), read_attempt as materialized (
			select repo, run_id, proves from locked where run_attempt is not distinct from $10::integer
		), run as (
			update delivery_runs r
			set jobs_unfetchable_at = null, jobs_unfetchable_reason = null, jobs_unfetchable_attempt = null,
				jobs_unfetchable_attempt_at = null, jobs_complete = r.jobs_complete or $9,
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
		), `+observationWrites(13)+`
		select exists (select 1 from locked), exists (select 1 from read_attempt), coalesce((select proves from read_attempt), false)
	`, append([]any{repo, runID, names, started, completed, conclusions, steps, stepConclusions, complete, attempt, listing.attempt, final}, observed.arguments()...)...).Scan(&found, &current, &proved); err != nil {
			return fmt.Errorf("write the jobs of run %d: %w", runID, err)
		}
		if !found {
			return fmt.Errorf("write the jobs of run %d of %s: %w", runID, repo, ErrRunGone)
		}
		return nil
	}
	if !final {
		err = appliedOnce(ctx, db, effectRunJobs, write)
	} else {
		err = appliedInTx(ctx, db, effectRunJobs, func(q dbWriter) error {
			if err := write(q); err != nil {
				return err
			}
			switch {
			case !proved && listing.numbered && !current:
				return fmt.Errorf("write the jobs of attempt %s of run %d of %s: %w", attemptText(attempt), runID, repo, ErrRunAttemptMoved)
			case !proved && listing.numbered:
				return fmt.Errorf("the jobs of attempt %s of run %d of %s: %w", attemptText(attempt), runID, repo, errJobsNotProved)
			case !proved:
				return nil
			}
			if _, err := q.Exec(ctx, `update delivery_runs r set jobs_final_digest = `+runJobsDigest+`
				where r.repo = $1 and r.run_id = $2`, repo, runID); err != nil {
				return fmt.Errorf("record the digest of the jobs of run %d: %w", runID, err)
			}
			return nil
		})
	}
	if err != nil {
		return err
	}
	if !current {
		return fmt.Errorf("write the jobs of attempt %s of run %d of %s: %w", attemptText(attempt), runID, repo, ErrRunAttemptMoved)
	}
	return nil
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

// MarkRunJobsUnfetchable records that GitHub answered the read of the jobs of attempt of run runID
// of repo with a 404, or that the App is not installed (reason), where the stored attempt is attempt
// and Dispatch holds no job row of the run. It writes the mark the previous release writes
// (jobs_unfetchable_at, jobs_unfetchable_reason) and names the attempt it covers
// (jobs_unfetchable_attempt, 0 where GitHub names none) with the time it wrote the mark
// (jobs_unfetchable_attempt_at, equal to jobs_unfetchable_at). The previous release never names the
// two attempt columns, and its mark and its jobs write each change jobs_unfetchable_at, so after
// either the two times differ and ListRunIDsSkippingJobs reads the jobs again: a stale attempt
// column causes a read, never a skip.
func MarkRunJobsUnfetchable(ctx context.Context, pool *store.Pool, repo string, runID int64, attempt *int, reason string) error {
	_, err := pool.Exec(ctx, `
		update delivery_runs
		set jobs_unfetchable_at = now(), jobs_unfetchable_reason = $4,
			jobs_unfetchable_attempt = coalesce($3::integer, 0), jobs_unfetchable_attempt_at = now()
		where repo = $1 and run_id = $2 and run_attempt is not distinct from $3::integer
			and not exists (select 1 from delivery_run_jobs where repo = $1 and run_id = $2)
	`, repo, runID, attempt, reason)
	return err
}

var unfetchableMarkSkips = `r.jobs_unfetchable_attempt = coalesce(listed.attempt, 0) and r.run_attempt is not distinct from listed.attempt
				and r.jobs_unfetchable_attempt_at = r.jobs_unfetchable_at`

// ListRunIDsSkippingJobs answers which completed runs of runs, as a listing names them, the caller
// does not read the jobs of: a run whose listed attempt is the stored one and that holds either this
// release's jobs-unfetchable mark of that attempt, its time still the mark's time
// (MarkRunJobsUnfetchable), or a proof of that attempt whose digest is the digest of the rows stored
// now, with no job row under other production settings. A mark of the previous release, which names
// no attempt, and a mark of another attempt never skip, so the jobs of a later attempt are read.
func ListRunIDsSkippingJobs(ctx context.Context, pool *store.Pool, repo string, runs []FetchedRun) (map[int64]bool, error) {
	return listedRunIDsSkippingJobs(ctx, pool, repo, runs, "")
}

func listedRunIDsSkippingJobs(ctx context.Context, pool *store.Pool, repo string, runs []FetchedRun, also string) (map[int64]bool, error) {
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
	where := `(r.jobs_unfetchable_at is not null and ` + unfetchableMarkSkips + `)
			or (r.run_attempt is not distinct from listed.attempt and ` + runJobsProofHolds + `)`
	if also != "" {
		where = `(` + where + `) and ` + also
	}
	rows, err := pool.Query(ctx, `
		select r.run_id
		from unnest($2::bigint[], $3::integer[]) as listed (run_id, attempt)
		join delivery_runs r on r.repo = $1 and r.run_id = listed.run_id
		where `+where, repo, ids, attempts)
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

const runJobsProofHolds = `r.jobs_final_attempt = coalesce(r.run_attempt, 0)
	and r.jobs_final_digest is not null and r.jobs_final_digest = ` + runJobsDigest + `
	and not exists (` + runJobRowUnderOtherProduction + `)`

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

func listRunJobsFailedForRuns(ctx context.Context, pool *store.Pool, repo string, runIDs []int64, names []string) (map[int64][]DeliveryRunJob, error) {
	return runJobsByRun(ctx, pool, runIDs, runJobsFailedForRunsQuery, repo, runIDs, nonNil(names))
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

func applyRunsCreated(start, end string) string {
	return runCreatedAt + ` >= ` + start + ` and ` + runCreatedAt + ` <= coalesce((
			` + firstShipCompletion("$1", "$4", "$5", ">= "+end) + `
		), 'infinity')`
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

func listWindowRuns(ctx context.Context, pool *store.Pool, repo string, production Production, from, to time.Time, started bool) (windowRuns, error) {
	query := windowApplyRunsQuery
	if started {
		query = windowRunsQuery
	}
	rows, err := pool.Query(ctx, query, repo, from, to, production.JobNames, production.ApplyStep, maxRunsPerWindow)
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

func ListPullRequestsInWindow(ctx context.Context, q store.Queryer, from, to time.Time) ([]DeliveryPullRequest, error) {
	rows, err := q.Query(ctx, `
		select `+PullRequestColumns+`, `+pullRequestShipColumns+`
		from delivery_pull_requests `+pullRequestShipJoin("delivery_pull_requests")+`
		where merged_at >= $1 and merged_at < $2
		order by merged_at, (repo || '#' || number) collate "C"
		limit $3
	`, from, to, maxPullRequestsPerWindow)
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
