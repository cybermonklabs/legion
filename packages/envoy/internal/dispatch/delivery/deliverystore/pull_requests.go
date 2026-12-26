package deliverystore

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverydata"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const PullRequestColumns = `repo, number, title, url, author, created_at, merged_at, first_commit_at, merge_commit_sha, additions, deletions, rework, issue_key, sessions, partial, unfetchable_at, unfetchable_reason, updated_at, attribution_title_keys, attribution_cited_issues, attribution_branch_keys, attribution_commit_keys, attribution_body_trailer_keys, attribution_commit_trailer_keys, attribution_head_repo, attribution_title_only_keys`
const MaxPullRequestsPerWindow = 50_000

var pullRequestByKey = store.NewStatement("delivery.pullRequestByKey", `select `+PullRequestColumns+` from delivery_pull_requests where repo = $1 and number = $2`, store.Read)
var upsertPullRequest = store.NewStatement("delivery.upsertPullRequest", `
	insert into delivery_pull_requests (
		repo, number, title, url, author, created_at, merged_at, first_commit_at,
		merge_commit_sha, additions, deletions, rework, issue_key, sessions, partial,
		attribution_title_keys, attribution_cited_issues, attribution_branch_keys, attribution_commit_keys,
		attribution_body_trailer_keys, attribution_commit_trailer_keys, attribution_head_repo, attribution_inputs_stale,
		attribution_title_only_keys, merge_event_at
	)
	values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24, $25)
	on conflict (repo, number) do update set
		title = excluded.title, url = excluded.url, author = excluded.author, created_at = excluded.created_at,
		merged_at = excluded.merged_at, merge_event_at = greatest(excluded.merge_event_at, delivery_pull_requests.merge_event_at),
		first_commit_at = excluded.first_commit_at, merge_commit_sha = excluded.merge_commit_sha,
		additions = excluded.additions, deletions = excluded.deletions, rework = excluded.rework,
		issue_key = excluded.issue_key, sessions = excluded.sessions, partial = excluded.partial,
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
		unfetchable_at = null, unfetchable_reason = null, updated_at = now()
	where delivery_pull_requests.partial or not excluded.partial`, store.Write)

const storeInputsSQL = `
	update delivery_pull_requests
	set attribution_title_keys = $3, attribution_cited_issues = $4, attribution_branch_keys = $5,
		attribution_commit_keys = $6, sessions = $7, attribution_checked_at = null,
		attribution_body_trailer_keys = $8, attribution_commit_trailer_keys = $9,
		attribution_head_repo = coalesce($11, attribution_head_repo), attribution_title_only_keys = $12,
		attribution_inputs_stale = false, attribution_gone_since = null, attribution_retry_after = null, updated_at = now()
	where repo = $1 and number = $2 and updated_at = $10 and {{input-guard}}`

var inputGuard = store.NewFragment("input-guard", "true")
var goneInputGuard = store.NewFragment("input-guard", "not attribution_inputs_stale and attribution_title_only_keys is not null")
var storeCurrentInputs = store.NewStatement("delivery.storeAttributionInputs", storeInputsSQL, store.Write).Compose(inputGuard)
var storeGoneInputs = store.NewStatement("delivery.storeGoneAttributionInputs", storeInputsSQL, store.Write).Compose(goneInputGuard)
var attributionGoneBackOff = store.NewStatement("delivery.attributionGoneBackOff", `
	update delivery_pull_requests set attribution_gone_since = coalesce(attribution_gone_since, now()),
		attribution_retry_after = now() + least(interval '1 day', greatest(interval '15 minutes', now() - coalesce(attribution_gone_since, now())))
	where repo = $1 and number = $2 and updated_at = $3 and (attribution_inputs_stale or attribution_title_only_keys is null)`, store.Write)
var forgetAttributionInputs = store.NewStatement("delivery.forgetAttributionInputs", `
	update delivery_pull_requests set attribution_inputs_stale = true, attribution_gone_since = null, attribution_retry_after = null,
		updated_at = greatest(clock_timestamp(), updated_at + interval '1 microsecond') where lower(repo) = lower($1) and number = $2`, store.Write)
var deletePullRequest = store.NewStatement("delivery.deletePullRequest", `delete from delivery_pull_requests where repo = $1 and number = $2`, store.Write)
var markPullRequestUnfetchable = store.NewStatement("delivery.markPullRequestUnfetchable", `update delivery_pull_requests set unfetchable_at = now(), unfetchable_reason = $3 where repo = $1 and number = $2 and (partial or attribution_title_keys is null)`, store.Write)
var countUnfetchablePullRequests = store.NewStatement("delivery.countUnfetchablePullRequests", `select count(*) from delivery_pull_requests where unfetchable_at is not null`, store.Read)
var listPartialPullRequests = store.NewStatement("delivery.listPartialPullRequests", `select `+PullRequestColumns+` from delivery_pull_requests where partial and unfetchable_at is null order by repo, number`, store.Read)
var listUnreadAttributionPullRequests = store.NewStatement("delivery.listUnreadAttributionPullRequests", `select `+PullRequestColumns+` from delivery_pull_requests where `+AttributionInputsUnread+` and not partial and unfetchable_at is null and (attribution_retry_after is null or attribution_retry_after <= now()) order by merged_at desc nulls last, repo, number limit $1`, store.Read)

func ScanPullRequest(row pgx.Row) (deliverydata.DeliveryPullRequest, error) {
	return scanPullRequest(row)
}

func scanPullRequest(row pgx.Row, extra ...any) (deliverydata.DeliveryPullRequest, error) {
	var pr deliverydata.DeliveryPullRequest
	var inputs deliverydata.AttributionInputs
	dest := []any{&pr.Repo, &pr.Number, &pr.Title, &pr.URL, &pr.Author, &pr.CreatedAt, &pr.MergedAt,
		&pr.FirstCommitAt, &pr.MergeCommitSHA, &pr.Additions, &pr.Deletions, &pr.Rework, &pr.IssueKey,
		&pr.Sessions, &pr.Partial, &pr.UnfetchableAt, &pr.UnfetchableReason, &pr.UpdatedAt,
		&inputs.TitleKeys, &inputs.CitedIssues, &inputs.BranchKeys, &inputs.CommitKeys,
		&inputs.BodyTrailerKeys, &inputs.CommitTrailerKeys, &inputs.HeadRepo, &inputs.TitleOnlyKeys}
	if err := row.Scan(append(dest, extra...)...); err != nil {
		return deliverydata.DeliveryPullRequest{}, err
	}
	if inputs.TitleKeys != nil {
		pr.Attribution = &inputs
	}
	return pr, nil
}

func PullRequest(ctx context.Context, db store.Queryer, repo string, number int) (deliverydata.DeliveryPullRequest, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) (deliverydata.DeliveryPullRequest, error) {
		return ScanPullRequest(pullRequestByKey.QueryRow(ctx, tx, repo, number))
	})
}

func UpsertPullRequestRow(ctx context.Context, tx pgx.Tx, pr deliverydata.DeliveryPullRequest, stale bool, mergeEventAt *time.Time) error {
	var inputs [7][]string
	var headRepo *string
	if a := pr.Attribution; a != nil {
		inputs = [7][]string{nonNil(a.TitleKeys), nonNil(a.CitedIssues), nonNil(a.BranchKeys), nonNil(a.CommitKeys), nonNil(a.BodyTrailerKeys), nonNil(a.CommitTrailerKeys), nonNil(a.TitleOnlyKeys)}
		headRepo = a.HeadRepo
	}
	_, err := upsertPullRequest.Exec(ctx, tx, pr.Repo, pr.Number, pr.Title, pr.URL, pr.Author, pr.CreatedAt, pr.MergedAt,
		pr.FirstCommitAt, pr.MergeCommitSHA, pr.Additions, pr.Deletions, pr.Rework, pr.IssueKey, nonNil(pr.Sessions), pr.Partial,
		inputs[0], inputs[1], inputs[2], inputs[3], inputs[4], inputs[5], headRepo, stale, inputs[6], mergeEventAt)
	return err
}

func StoreAttributionInputs(ctx context.Context, db *store.Pool, repo string, number int, listed time.Time, inputs deliverydata.AttributionInputs, sessions []string) error {
	return writeAttributionInputs(ctx, db, repo, number, listed, inputs, sessions, false)
}

func StoreGoneAttributionInputs(ctx context.Context, db *store.Pool, repo string, number int, listed time.Time, inputs deliverydata.AttributionInputs, sessions []string) error {
	if err := writeAttributionInputs(ctx, db, repo, number, listed, inputs, sessions, true); err != nil {
		return err
	}
	return Do(ctx, db, func(tx pgx.Tx) error {
		_, err := attributionGoneBackOff.Exec(ctx, tx, repo, number, listed)
		return err
	})
}

func writeAttributionInputs(ctx context.Context, db *store.Pool, repo string, number int, listed time.Time, inputs deliverydata.AttributionInputs, sessions []string, gone bool) error {
	return Do(ctx, db, func(tx pgx.Tx) error {
		args := []any{repo, number, nonNil(inputs.TitleKeys), nonNil(inputs.CitedIssues), nonNil(inputs.BranchKeys),
			nonNil(inputs.CommitKeys), nonNil(sessions), nonNil(inputs.BodyTrailerKeys), nonNil(inputs.CommitTrailerKeys), listed, inputs.HeadRepo, nonNil(inputs.TitleOnlyKeys)}
		if gone {
			_, err := storeGoneInputs.Exec(ctx, tx, args...)
			return err
		}
		_, err := storeCurrentInputs.Exec(ctx, tx, args...)
		return err
	})
}

func ForgetAttributionInputs(ctx context.Context, db *store.Pool, repo string, number int) error {
	err := Do(ctx, db, func(tx pgx.Tx) error { _, err := forgetAttributionInputs.Exec(ctx, tx, repo, number); return err })
	if err != nil {
		return fmt.Errorf("forget the attribution inputs of %s#%d: %w", repo, number, err)
	}
	return nil
}

func DeletePullRequest(ctx context.Context, db *store.Pool, repo string, number int) error {
	return Do(ctx, db, func(tx pgx.Tx) error { _, err := deletePullRequest.Exec(ctx, tx, repo, number); return err })
}

func MarkPullRequestUnfetchable(ctx context.Context, db *store.Pool, repo string, number int, reason string) error {
	return Do(ctx, db, func(tx pgx.Tx) error {
		_, err := markPullRequestUnfetchable.Exec(ctx, tx, repo, number, reason)
		return err
	})
}

func CountUnfetchablePullRequests(ctx context.Context, db *store.Pool) (int, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) (int, error) {
		var count int
		err := countUnfetchablePullRequests.QueryRow(ctx, tx).Scan(&count)
		return count, err
	})
}

func ListPartialPullRequests(ctx context.Context, db *store.Pool) ([]deliverydata.DeliveryPullRequest, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) ([]deliverydata.DeliveryPullRequest, error) {
		return collectPullRequests(listPartialPullRequests.Query(ctx, tx))
	})
}

func ListUnreadAttributionPullRequests(ctx context.Context, db *store.Pool, limit int) ([]deliverydata.DeliveryPullRequest, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) ([]deliverydata.DeliveryPullRequest, error) {
		return collectPullRequests(listUnreadAttributionPullRequests.Query(ctx, tx, limit))
	})
}

func collectPullRequests(rows pgx.Rows, err error) ([]deliverydata.DeliveryPullRequest, error) {
	if err != nil {
		return nil, err
	}
	prs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (deliverydata.DeliveryPullRequest, error) { return ScanPullRequest(row) })
	if prs == nil && err == nil {
		prs = []deliverydata.DeliveryPullRequest{}
	}
	return prs, err
}
