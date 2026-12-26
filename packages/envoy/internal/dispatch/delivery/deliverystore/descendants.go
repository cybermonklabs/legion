package deliverystore

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var liftSeedTimeout = store.NewStatement("delivery.seedLiftTimeout", `select set_config('statement_timeout', '0', true)`, store.Read)
var seedPullRequests = store.NewStatement("delivery.seedPullRequests", `insert into delivery_pull_requests (repo, number, title, url, author, created_at, merged_at, first_commit_at, merge_commit_sha, additions, deletions, rework, issue_key, sessions, partial, attribution_title_keys, attribution_cited_issues, attribution_branch_keys, attribution_commit_keys, attribution_body_trailer_keys, attribution_commit_trailer_keys)
	select repo, number, title, url, author, created, merged, first_commit, sha, additions, deletions, rework, issue, '{}', false, case when issue is null then '{}'::text[] else array[issue] end, '{}', '{}', '{}', '{}', '{}'
	from unnest($1::text[], $2::int[], $3::text[], $4::text[], $5::text[], $6::timestamptz[], $7::timestamptz[], $8::timestamptz[], $9::text[], $10::int[], $11::int[], $12::bool[], $13::text[]) as seeded(repo, number, title, url, author, created, merged, first_commit, sha, additions, deletions, rework, issue)`, store.Write)
var seedRuns = store.NewStatement("delivery.seedRuns", `insert into delivery_runs (repo, run_id, kind, pr_number, head_sha, head_commit_at, started_at, created_at, completed_at, conclusion, url, head_branch, event, jobs_complete)
	select $1, id, kind, pr, sha, head_at, started, created, completed, conclusion, url, branch, event, complete from unnest($2::bigint[], $3::text[], $4::int[], $5::text[], $6::timestamptz[], $7::timestamptz[], $8::timestamptz[], $9::timestamptz[], $10::text[], $11::text[], $12::text[], $13::text[], $14::bool[]) as seeded(id, kind, pr, sha, head_at, started, created, completed, conclusion, url, branch, event, complete)`, store.Write)
var seedJobs = store.NewStatement("delivery.seedJobs", `insert into delivery_run_jobs (repo, run_id, name, started_at, completed_at, conclusion) select $1, run, name, started, completed, conclusion from unnest($2::bigint[], $3::text[], $4::timestamptz[], $5::timestamptz[], $6::text[]) as seeded(run, name, started, completed, conclusion)`, store.Write)
var recordLinearDeploys = store.NewStatement("delivery.recordLinearDeploys", `insert into deploys (repo, program, commit_sha, deployed_at, source, run_id, url, recorded_by, run_completed_at, fanned_out_at) select lower($1), 'delivery', commit, at, 'delivery_run', run, '', $5::jsonb, at, at from unnest($2::bigint[], $3::text[], $4::timestamptz[]) with ordinality as applied(run, commit, at, i) order by applied.i on conflict (source, run_id) where run_id is not null do nothing`, store.Write)
var linearMergedPullRequests = store.NewStatement("delivery.linearMergedPullRequests", `select number, merged_at, coalesce(merge_commit_sha, '') from delivery_pull_requests where lower(repo) = lower($1) and merged_at is not null order by merged_at, (repo || '#' || number) collate "C"`, store.Read)
var attributeLinearPullRequests = store.NewStatement("delivery.attributeLinearPullRequests", `with shipped as (select * from unnest($2::int[], $3::text[], $4::timestamptz[], $5::bigint[]) with ordinality as pr(number, merge, merged, run, i)), attributed as (insert into pull_request_deploys (repo, number, merge_sha, deploy_id) select lower($1), shipped.number, shipped.merge, d.id from shipped join deploys d on d.source = 'delivery_run' and d.run_id = shipped.run returning number) select delivery_change_log('pull_request', null::text, $1::text, shipped.number::text, shipped.merged, shipped.merged) from attributed join shipped on shipped.number = attributed.number order by shipped.i`, store.Write)
var githubPullRequestHead = store.NewStatement("delivery.githubPullRequestHead", `select head_sha, state, title from pull_request_heads where lower(repo) = lower($1) and number = $2 and facts_at = checked_at order by repo limit 1`, store.Read)

func seed(ctx context.Context, db *store.Pool, project, what string, write func(pgx.Tx) error) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin the write of the %s of %s: %w", what, project, err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := liftSeedTimeout.Exec(ctx, tx); err != nil {
		return fmt.Errorf("lift the statement_timeout of the write of the %s of %s: %w", what, project, err)
	}
	if err := write(tx); err != nil {
		return fmt.Errorf("write the %s of %s: %w", what, project, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit the write of the %s of %s: %w", what, project, err)
	}
	return nil
}
func SeedPullRequests(ctx context.Context, db *store.Pool, project string, repos []string, numbers []int32, titles, urls, authors []string, created, merged []time.Time, first []*time.Time, shas []string, additions, deletions []int32, rework []bool, issues []*string) error {
	return seed(ctx, db, project, "pull requests", func(tx pgx.Tx) error {
		_, err := seedPullRequests.Exec(ctx, tx, repos, numbers, titles, urls, authors, created, merged, first, shas, additions, deletions, rework, issues)
		return err
	})
}
func SeedRuns(ctx context.Context, db *store.Pool, project, repo string, ids []int64, kinds []string, prs []*int32, shas []string, headAt, started, created []time.Time, completed []*time.Time, conclusions []*string, urls []string, branches, events []*string, complete []bool) error {
	return seed(ctx, db, project, "runs", func(tx pgx.Tx) error {
		_, err := seedRuns.Exec(ctx, tx, repo, ids, kinds, prs, shas, headAt, started, created, completed, conclusions, urls, branches, events, complete)
		return err
	})
}
func SeedJobs(ctx context.Context, db *store.Pool, project, repo string, ids []int64, names []string, started, completed []*time.Time, conclusions []*string) error {
	return seed(ctx, db, project, "jobs", func(tx pgx.Tx) error {
		_, err := seedJobs.Exec(ctx, tx, repo, ids, names, started, completed, conclusions)
		return err
	})
}
func RecordLinearDeploys(ctx context.Context, db *store.Pool, repo string, runs []int64, commits []string, at []time.Time, actor json.RawMessage) error {
	return Do(ctx, db, func(tx pgx.Tx) error {
		_, err := recordLinearDeploys.Exec(ctx, tx, repo, runs, commits, at, actor)
		return err
	})
}

type LinearMergedPullRequest struct {
	Number   int32
	MergedAt time.Time
	Merge    string
}

func LinearMergedPullRequests(ctx context.Context, db *store.Pool, repo string) ([]LinearMergedPullRequest, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) ([]LinearMergedPullRequest, error) {
		rows, err := linearMergedPullRequests.Query(ctx, tx, repo)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowToStructByPos[LinearMergedPullRequest])
	})
}
func AttributeLinearPullRequests(ctx context.Context, db *store.Pool, repo string, numbers []int32, merges []string, merged []time.Time, runs []int64) error {
	return Do(ctx, db, func(tx pgx.Tx) error {
		_, err := attributeLinearPullRequests.Exec(ctx, tx, repo, numbers, merges, merged, runs)
		return err
	})
}

type GitHubHead struct{ SHA, State, Title string }

func GitHubPullRequestHead(ctx context.Context, db store.Queryer, repo string, number int) (GitHubHead, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) (GitHubHead, error) {
		var head GitHubHead
		err := githubPullRequestHead.QueryRow(ctx, tx, repo, number).Scan(&head.SHA, &head.State, &head.Title)
		return head, err
	})
}
