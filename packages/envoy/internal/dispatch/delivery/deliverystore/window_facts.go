package deliverystore

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverydata"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var windowFactsCreate = store.NewStatement("delivery.windowFactsCreate", `insert into pull_request_window_facts (repo, number, head_sha, unread, updated_at)
	values ($1, $2, $3, $4, clock_timestamp()) on conflict (repo, number) do update set updated_at = pull_request_window_facts.updated_at where false`, store.Write)
var windowFactsTouch = store.NewStatement("delivery.windowFactsTouch", `insert into pull_request_window_facts (repo, number, head_sha, unread, updated_at)
	values ($1, $2, $3, $4, clock_timestamp()) on conflict (repo, number) do update set updated_at = clock_timestamp()`, store.Write)
var windowQueueRequest = store.NewStatement("delivery.windowQueueRequest", `update pull_request_window_facts set queue_request = nextval('merge_window_queue_requests')
	where repo = $1 and number = $2 and ($3 or ((queued or queue_request is not null) and
		($4 or ($5 and stack_base <> '' and stack_base <> $6 and ($7::timestamptz is null or event_at is null or $7 >= event_at)))))`, store.Write)
var windowPullRequestEventWrite = store.NewStatement("delivery.windowPullRequestEventWrite", `with stamp as materialized (select clock_timestamp() as written_at)
	update pull_request_window_facts f set head_sha = case when $3 <> '' then $3 else f.head_sha end,
		draft = coalesce($4, f.draft), cross_repository = coalesce($5, f.cross_repository),
		stack_head = case when $6 then $3 else f.stack_head end, stack_base = case when $6 then $7 else f.stack_base end,
		stack_number = case when $6 then $8 else f.stack_number end, stack_base_ref = case when $6 then $9 else f.stack_base_ref end,
		event_at = greatest(f.event_at, $10),
		changed_files = case when $14::bigint is not null then $14 when $3 <> '' and $3 <> f.head_sha then null else f.changed_files end,
		additions = case when $15::bigint is not null then $15 when $3 <> '' and $3 <> f.head_sha then null else f.additions end,
		deletions = case when $16::bigint is not null then $16 when $3 <> '' and $3 <> f.head_sha then null else f.deletions end,
		closed_head = case when $12 and $10::timestamptz is not null and (f.event_at is null or $10 > f.event_at) then null else f.closed_head end,
		updated_at = stamp.written_at,
		unread = array(select distinct u from unnest(f.unread || '{}'::text[]) u where not (u = any($11::text[])) order by u),
		unread_causes = (coalesce(f.unread_causes, '{}'::jsonb) - ('{}'::text[] || $11::text[] ||
			(case when $3 <> '' and $3 <> f.head_sha then $13::text[] else '{}'::text[] end)::text[])) || coalesce(null::jsonb, '{}'::jsonb)
	from stamp where f.repo = $1 and f.number = $2 and ($10::timestamptz is null or f.event_at is null or $10 >= f.event_at)`, store.Write)
var windowReviewTouch = store.NewStatement("delivery.windowReviewTouch", `with stamp as materialized (select clock_timestamp() as written_at)
	update pull_request_window_facts f set updated_at = stamp.written_at from stamp where f.repo = $1 and f.number = $2`, store.Write)
var windowReviewDismiss = store.NewStatement("delivery.windowReviewDismiss", `update pull_request_reviews set state = 'DISMISSED' where repo = $1 and number = $2 and review_id = $3`, store.Write)
var windowReviewWrite = store.NewStatement("delivery.windowReviewWrite", `insert into pull_request_reviews (repo, number, reviewer, review_id, state, commit_sha, submitted_at, write_access)
	values ($1, $2, $3, $4, $5, $6, $7, $8) on conflict (repo, number, reviewer) do update
	set review_id = excluded.review_id, state = excluded.state, commit_sha = excluded.commit_sha, submitted_at = excluded.submitted_at, write_access = excluded.write_access
	where (excluded.submitted_at, excluded.review_id, excluded.state = 'DISMISSED') >
		(pull_request_reviews.submitted_at, pull_request_reviews.review_id, pull_request_reviews.state = 'DISMISSED')`, store.Write)
var windowApprovalCheckAsk = store.NewStatement("delivery.windowApprovalCheckAsk", `with asked as (
	update pull_request_window_facts f set approval_check_asked = $4, approval_check_asked_at = clock_timestamp()
	where f.repo = $1 and f.number = $2 and f.head_sha = $3 and $4 > coalesce(f.approval_check_asked, 0)
		and not coalesce(f.approval_check_head = f.head_sha and f.approval_check_name = $5
			and (f.approval_check_run_id > $4 or f.approval_check_run_id = $4 and (f.approval_check_conclusion is not null or not $6)), false)
		and exists (select from merge_window_repositories w where w.repo = f.repo and $5 = any(w.required_checks)) returning f.repo)
	select pg_notify($7, repo) from asked`, store.Write)
var windowMergeGroupCreate = store.NewStatement("delivery.windowMergeGroupCreate", `insert into merge_window_merge_groups as kept (repo, head_sha, head_ref, base_sha) values ($1, $2, $3, $4)
	on conflict (repo, head_sha) do update set head_ref = excluded.head_ref, base_sha = excluded.base_sha where kept.head_ref = '' and excluded.head_ref <> ''`, store.Write)
var windowMergeGroupDestroy = store.NewStatement("delivery.windowMergeGroupDestroy", `insert into merge_window_merge_groups as kept (repo, head_sha, head_ref, base_sha, destroyed_at) values ($1, $2, $3, $4, now())
	on conflict (repo, head_sha) do update set head_ref = case when kept.head_ref = '' and excluded.head_ref <> '' then excluded.head_ref else kept.head_ref end,
		base_sha = case when kept.head_ref = '' and excluded.head_ref <> '' then excluded.base_sha else kept.base_sha end,
		destroyed_at = coalesce(kept.destroyed_at, excluded.destroyed_at)
	where kept.destroyed_at is null or (kept.head_ref = '' and excluded.head_ref <> '')`, store.Write)
var windowCodeOwnersOwe = store.NewStatement("delivery.windowCodeOwnersOwe", `update merge_window_repositories set code_owners_owed = true where repo = $1 and 'refs/heads/' || default_branch = $2 and not code_owners_owed`, store.Write)
var windowBaseMove = store.NewStatement("delivery.windowBaseMove", `update merge_window_repositories set base_sha = $3, base_moved_at = clock_timestamp() where repo = $1 and 'refs/heads/' || default_branch = $2 and base_sha = $4 and $4 <> ''`, store.Write)
var windowBaseLock = store.NewStatement("delivery.windowBaseLock", `select pg_advisory_xact_lock(hashtextextended($1, 0))`, store.Lock)
var windowBaseForcePush = store.NewStatement("delivery.windowBaseForcePush", `with marked as (
	insert into merge_window_base_force_pushes as kept (repo, base_ref, pushed_at, invalidated_at, uncertain)
	values ($1, $2, coalesce($3::timestamptz, '-infinity'), clock_timestamp(), $4) on conflict (repo, base_ref) do update
	set pushed_at = greatest(kept.pushed_at, excluded.pushed_at), invalidated_at = greatest(kept.invalidated_at, clock_timestamp()), uncertain = excluded.uncertain
	where $3::timestamptz is null or excluded.pushed_at >= kept.pushed_at returning repo, base_ref)
	select true, case when exists (select from pull_request_heads h where lower(h.repo) = lower(m.repo) and h.state = 'open' and h.base_ref = m.base_ref)
		or exists (select from pull_request_window_files f where f.repo = m.repo and f.base_ref = m.base_ref) then pg_notify($5, m.repo) end from marked m`, store.Write)
var windowRepositoryRead = store.NewStatement("delivery.windowRepositoryRead", `select repo, default_branch, base_sha, required_checks, read_at, required_check_apps, merge_queue,
	required_approving_review_count, require_code_owner_review, require_last_push_approval, required_review_thread_resolution,
	required_reviewers, reviews_read, coalesce(private, false), github_readiness_complete_at from merge_window_repositories where repo = $1`, store.Read)
var windowGroupsRead = store.NewStatement("delivery.windowGroupsRead", `select array(select head_sha from merge_window_merge_groups
	where repo = $1 and destroyed_at is null order by head_sha), `+cievents.ServingSelect, store.Read)
var windowQueueRead = store.NewStatement("delivery.windowQueueRead", `select read_at, entries from merge_window_queues where repo = $1`, store.Read)
var windowReviewsRead = store.NewStatement("delivery.windowReviewsRead", `select r.number, r.reviewer, r.review_id, r.state, r.commit_sha, r.submitted_at, r.state in ('APPROVED', 'CHANGES_REQUESTED') and not r.write_access
	from pull_request_reviews r join pull_request_heads h on lower(h.repo) = lower(r.repo) and h.number = r.number where r.repo = $1 and h.state = 'open' order by r.number, r.reviewer`, store.Read)

func EnsureWindowFacts(ctx context.Context, tx pgx.Tx, touch bool, args ...any) error {
	if touch {
		_, err := windowFactsTouch.Exec(ctx, tx, args...)
		return err
	}
	_, err := windowFactsCreate.Exec(ctx, tx, args...)
	return err
}
func RequestWindowQueue(ctx context.Context, tx pgx.Tx, args ...any) (bool, error) {
	tag, err := windowQueueRequest.Exec(ctx, tx, args...)
	return tag.RowsAffected() > 0, err
}
func WriteWindowPullRequestEvent(ctx context.Context, tx pgx.Tx, args ...any) (bool, error) {
	tag, err := windowPullRequestEventWrite.Exec(ctx, tx, args...)
	return tag.RowsAffected() > 0, err
}
func TouchWindowReview(ctx context.Context, tx pgx.Tx, repo string, number int) error {
	_, err := windowReviewTouch.Exec(ctx, tx, repo, number)
	return err
}
func DismissWindowReview(ctx context.Context, tx pgx.Tx, args ...any) error {
	_, err := windowReviewDismiss.Exec(ctx, tx, args...)
	return err
}
func WriteWindowReview(ctx context.Context, tx pgx.Tx, review deliverydata.PullRequestReview, writeAccess bool) error {
	_, err := windowReviewWrite.Exec(ctx, tx, review.Repo, review.Number, review.Reviewer, review.ReviewID, review.State, review.CommitSHA, review.SubmittedAt, writeAccess)
	return err
}
func AskWindowApprovalCheck(ctx context.Context, tx pgx.Tx, args ...any) (bool, error) {
	tag, err := windowApprovalCheckAsk.Exec(ctx, tx, args...)
	return tag.RowsAffected() > 0, err
}
func RecordWindowMergeGroup(ctx context.Context, db any, destroyed bool, args ...any) (bool, error) {
	if destroyed {
		tag, err := store.RunOn(db).ExecStatement(ctx, windowMergeGroupDestroy, args...)
		return tag.RowsAffected() > 0, err
	}
	tag, err := store.RunOn(db).ExecStatement(ctx, windowMergeGroupCreate, args...)
	return tag.RowsAffected() > 0, err
}
func OweWindowCodeOwners(ctx context.Context, db any, args ...any) error {
	_, err := store.RunOn(db).ExecStatement(ctx, windowCodeOwnersOwe, args...)
	return err
}
func MoveWindowBase(ctx context.Context, db any, args ...any) (bool, error) {
	tag, err := store.RunOn(db).ExecStatement(ctx, windowBaseMove, args...)
	return tag.RowsAffected() > 0, err
}

// LockWindowBase waits for the repository's base lock and holds it to the end of the caller's
// transaction. On the pool it holds nothing past its answer: it only waits out the current holder.
func LockWindowBase(ctx context.Context, db any, repo string) error {
	key := "merge_window_base:" + repo
	switch db := db.(type) {
	case *store.Pool:
		return db.ExecLockWaitStatement(ctx, windowBaseLock, key)
	case pgx.Tx:
		return windowBaseLock.ExecLockWait(ctx, db, key)
	}
	return fmt.Errorf("delivery store: %T is neither the store's pool nor a transaction", db)
}

func MarkWindowBaseForcePush(ctx context.Context, db any, args ...any) (bool, error) {
	var wrote bool
	err := store.RunOn(db).QueryRowStatement(ctx, windowBaseForcePush, args...).Scan(&wrote, nil)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return wrote, err
}
func ReadWindowRepository(ctx context.Context, db any, repo string) (*deliverydata.WindowRepository, error) {
	var r deliverydata.WindowRepository
	var queue *bool
	err := store.RunOn(db).QueryRowStatement(ctx, windowRepositoryRead, repo).Scan(&r.Repo, &r.DefaultBranch, &r.BaseSHA, &r.RequiredChecks, &r.ReadAt,
		&r.Rules.CheckApps, &queue, &r.Reviews.Approvals, &r.Reviews.CodeOwners, &r.Reviews.LastPushApproval,
		&r.Reviews.ThreadResolution, &r.Reviews.RequiredReviewers, &r.ReviewsRead, &r.Private, &r.GitHubReadinessCompleteAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	r.Rules.Read, r.Rules.MergeQueue = queue != nil, queue != nil && *queue
	return &r, err
}

// ReadWindowGroups answers the heads of the repository's open merge groups and whether the CI
// evidence is served in the event mode.
func ReadWindowGroups(ctx context.Context, db any, repo string) (groups []string, eventCIEvidence bool, err error) {
	err = store.RunOn(db).QueryRowStatement(ctx, windowGroupsRead, repo).Scan(&groups, &eventCIEvidence)
	return groups, eventCIEvidence, err
}
func ReadWindowQueue(ctx context.Context, db any, repo string) (*time.Time, []deliverydata.WindowQueueEntry, error) {
	var at *time.Time
	var entries []deliverydata.WindowQueueEntry
	err := store.RunOn(db).QueryRowStatement(ctx, windowQueueRead, repo).Scan(&at, &entries)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, nil
	}
	return at, entries, err
}
func ReadWindowReviews(ctx context.Context, db any, repo string) ([]deliverydata.WindowReviewRow, error) {
	rows, err := store.RunOn(db).QueryStatement(ctx, windowReviewsRead, repo)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (deliverydata.WindowReviewRow, error) {
		r := deliverydata.WindowReviewRow{Review: deliverydata.PullRequestReview{Repo: repo}}
		err := row.Scan(&r.Review.Number, &r.Review.Reviewer, &r.Review.ReviewID, &r.Review.State, &r.Review.CommitSHA, &r.Review.SubmittedAt, &r.Unconfirmed)
		return r, err
	})
}
