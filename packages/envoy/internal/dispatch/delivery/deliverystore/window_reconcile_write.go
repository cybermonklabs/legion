package deliverystore

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverydata"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var windowApprovalAsksAnswer = store.NewStatement("delivery.windowApprovalAsksAnswer", `update pull_request_window_facts f set approval_check_asked_at = null,
	unread = array(select distinct u from unnest(f.unread || $4::text[]) u where not (u = any($5::text[])) order by u),
	unread_causes = (coalesce(f.unread_causes, '{}'::jsonb) - ($4::text[] || $5::text[] || '{}'::text[])) || coalesce(jsonb_build_object($6::text, asked.cause)::jsonb, '{}'::jsonb)
	from unnest($2::integer[], $3::timestamptz[], $7::text[]) as asked(number, at, cause)
	where f.repo = $1 and f.number = asked.number and f.approval_check_asked_at = asked.at returning f.number`, store.Write)
var windowApprovalsMarkUnread = store.NewStatement("delivery.windowApprovalsMarkUnread", `with candidates as (
	select f.repo, f.number from pull_request_window_facts f where f.repo = any($1::text[])
		and exists (select from pull_request_reviews r where r.repo = f.repo and r.number = f.number and r.state in ('APPROVED', 'CHANGES_REQUESTED') and not r.write_access)
		and not exists (select from pull_request_heads h where lower(h.repo) = lower(f.repo) and h.number = f.number and h.state <> 'open')
	), marked as (update pull_request_window_facts f
	set unread = array(select distinct u from unnest(unread || $2::text[]) u where not (u = any($3::text[])) order by u),
		unread_causes = (coalesce(unread_causes, '{}'::jsonb) - ($2::text[] || $3::text[] || '{}'::text[])) || coalesce($5::jsonb, '{}'::jsonb)
	from candidates c where f.repo = c.repo and f.number = c.number and (not ($4 = any(f.unread)) or f.unread_causes->>$4 is distinct from $6))
	select repo, number from candidates`, store.Write)
var windowReviewsMarkUnread = store.NewStatement("delivery.windowReviewsMarkUnread", `update pull_request_window_facts
	set unread = array(select distinct u from unnest(unread || $3::text[]) u where not (u = any($4::text[])) order by u),
		unread_causes = (coalesce(unread_causes, '{}'::jsonb) - ($3::text[] || $4::text[] || '{}'::text[])) || coalesce($5::jsonb, '{}'::jsonb)
	where repo = $1 and number = any($2::integer[]) and (not (unread && $3::text[]) or unread_causes->>$6 is distinct from $7)`, store.Write)
var windowLegacyChecksPrune = store.NewStatement("delivery.windowLegacyChecksPrune", `delete from pull_request_window_checks c
	where c.repo = $1 and c.updated_at < $2::timestamptz - $3::interval and not exists (select 1 from pull_request_heads h
		where lower(h.repo) = lower(c.repo) and h.number = c.number and h.head_sha = c.head_sha and h.state = 'open')`, store.Write)
var windowEventChecksPrune = store.NewStatement("delivery.windowEventChecksPrune", `delete from pull_request_event_window_checks c
	where c.repo = $1 and c.updated_at < $2::timestamptz - $3::interval and not exists (select 1 from pull_request_heads h
		where lower(h.repo) = lower(c.repo) and h.number = c.number and h.head_sha = c.head_sha and h.state = 'open')`, store.Write)
var windowClosedRepairsPrune = store.NewStatement("delivery.windowClosedRepairsPrune", `delete from merge_window_repairs d where d.repo = $1
	and exists (select from pull_request_heads h where lower(h.repo) = lower(d.repo) and h.number = d.number and h.state <> 'open')`, store.Write)
var windowRepositoryWrite = store.NewStatement("delivery.windowRepositoryWrite", `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at, required_check_apps, merge_queue,
	required_approving_review_count, require_code_owner_review, require_last_push_approval, required_review_thread_resolution,
	required_reviewers, reviews_read, private, complete_read_at, code_owners_owed)
	values ($1, $2, $3, $4, coalesce($5, $16::timestamptz), $7::jsonb, $8, $9, $10, $11, $12, $13, true, $18, case when $15 then $16::timestamptz end, not $14)
	on conflict (repo) do update set default_branch = excluded.default_branch,
		base_sha = case when merge_window_repositories.base_sha = $6 or merge_window_repositories.default_branch <> excluded.default_branch then excluded.base_sha else merge_window_repositories.base_sha end,
		required_checks = excluded.required_checks, read_at = coalesce($5::timestamptz, merge_window_repositories.read_at), required_check_apps = excluded.required_check_apps, merge_queue = excluded.merge_queue,
		required_approving_review_count = excluded.required_approving_review_count, require_code_owner_review = excluded.require_code_owner_review,
		require_last_push_approval = excluded.require_last_push_approval, required_review_thread_resolution = excluded.required_review_thread_resolution,
		required_reviewers = excluded.required_reviewers, reviews_read = true, private = excluded.private,
		complete_read_at = coalesce(excluded.complete_read_at, merge_window_repositories.complete_read_at),
		repair_passes = case when $15 then 0 else merge_window_repositories.repair_passes + 1 end,
		mergeable_unknown_reads = case when not $15 then merge_window_repositories.mergeable_unknown_reads when not $17 then 0
			when merge_window_repositories.mergeable_unknown_base is not distinct from $3 then merge_window_repositories.mergeable_unknown_reads + 1 else 1 end,
		mergeable_unknown_base = case when not $15 then merge_window_repositories.mergeable_unknown_base when $17 then $3 end,
		code_owners_owed = case when $14 and merge_window_repositories.base_sha = $6 then false else merge_window_repositories.code_owners_owed end`, store.Write)
var windowPullInsert = store.NewStatement("delivery.windowPullInsert", `insert into pull_request_window_facts (repo, number, head_sha) values ($1, $2, $3) on conflict do nothing`, store.Write)
var windowPullLock = store.NewStatement("delivery.windowPullLock", `select updated_at < $3, (queued or queue_request is not null) and stack_base <> '' and stack_base <> $4,
	not exists (select from pull_request_heads h where lower(h.repo) = lower($1) and h.number = $2 and h.state = 'open' and h.head_sha = $5)
	from pull_request_window_facts where repo = $1 and number = $2 for update`, store.Lock)
var windowReviewsDelete = store.NewStatement("delivery.windowReviewsDelete", `delete from pull_request_reviews where repo = $1 and number = $2 and state <> 'DISMISSED'`, store.Write)
var windowPullWrite = store.NewStatement("delivery.windowPullWrite", `with stamp as materialized (select clock_timestamp() as written_at)
	update pull_request_window_facts set head_sha = $3, draft = $4, updated_at = stamp.written_at, event_at = greatest(event_at, $5),
	changed_files = case when head_sha = $3 then changed_files end, additions = case when head_sha = $3 then additions end, deletions = case when head_sha = $3 then deletions end,
	stack_head = case when $6 then stack_head else $3 end, stack_base = case when $6 then stack_base else $7 end,
	stack_number = case when $6 then stack_number else $8 end, stack_base_ref = case when $6 then stack_base_ref else $9 end,
	queue_request = case when $13 then nextval('merge_window_queue_requests') else queue_request end, cross_repository = coalesce($10, cross_repository),
	closed_head = case when $14 then null else $3 end, approval_check_head = case when $15 then $3 else approval_check_head end,
	approval_check_name = case when $15 then $16 else approval_check_name end, approval_check_run_id = case when $15 then $17::bigint else approval_check_run_id end,
	approval_check_app_id = case when $15 then $18::bigint else approval_check_app_id end, approval_check_conclusion = case when $15 then $19::text else approval_check_conclusion end,
	approval_check_completed_at = case when $15 then $20::timestamptz else approval_check_completed_at end,
	approval_check_answered = case when $15 then greatest(approval_check_answered, (select max((run->>'id')::bigint) from pull_request_serving_window_checks c
		cross join jsonb_array_elements(case jsonb_typeof(c.settlement->'check_runs') when 'array' then c.settlement->'check_runs' else '[]' end) run
		where c.repo = $1 and c.number = $2 and c.head_sha = $3 and c.updated_at < $22 and run->>'name' = $16)) else approval_check_answered end,
	approval_check_asked_at = case when $21 and approval_check_asked_at < $22 then null else approval_check_asked_at end,
	review_decision = case when $14 then $24 else review_decision end, review_decision_head = case when $14 then $3 else review_decision_head end,
	labels = coalesce($25::text[], labels),
	unread = array(select distinct u from unnest(unread || $11::text[]) u where not (u = any($12::text[])) order by u),
	unread_causes = (coalesce(unread_causes, '{}'::jsonb) - ($11::text[] || $12::text[] || '{}'::text[])) || coalesce($23::jsonb, '{}'::jsonb)
	from stamp where repo = $1 and number = $2`, store.Write)
var windowClaimRetry = store.NewStatement("delivery.windowClaimRetry", `with owed as (
	insert into pull_request_link_reads (repo, number, generation, due_at)
	select lower($1), $2, nextval('pull_request_link_read_generations'), clock_timestamp() + $8::interval
	where exists (select from pull_request_heads h where lower(h.repo) = lower($1) and h.number = $2 and h.state = 'open'
		and (h.head_sha <> $3 or h.head_ref <> $4 or h.base_ref <> $5 or ($6 and merge_bot_claimed_issue(h, $7::timestamptz) is null)))
	on conflict (repo, number) do update set generation = excluded.generation returning repo) select pg_notify($9, '') from owed`, store.Write)
var windowApartMarkUnread = store.NewStatement("delivery.windowApartMarkUnread", `with apart as (
	select f.repo, f.number from pull_request_window_facts f where f.repo = $1 and f.number = $2 and f.head_sha = $3 and f.updated_at < $4
		and not exists (select from pull_request_heads h where lower(h.repo) = lower(f.repo) and h.number = f.number and h.state = 'open' and h.head_sha = f.head_sha)
	), marked as (update pull_request_window_facts f
	set unread = array(select distinct u from unnest(f.unread || $5::text[]) u where not (u = any('{}'::text[])) order by u),
		unread_causes = (coalesce(f.unread_causes, '{}'::jsonb) - ($5::text[] || '{}'::text[] || '{}'::text[])) || coalesce($6::jsonb, '{}'::jsonb)
	from apart where f.repo = apart.repo and f.number = apart.number and (not ($7 = any(f.unread)) or f.unread_causes->>$7 is distinct from $8))
	select exists (select from apart)`, store.Write)
var windowHeadAnswerNotify = store.NewStatement("delivery.windowHeadAnswerNotify", `select pg_notify($6, ''), (
	select pg_notify($7, lower($1)) from pull_request_link_reads where repo = lower($1) and number = $2 and due_at <= clock_timestamp())
	where exists (select from pull_request_heads where lower(repo) = lower($1) and number = $2 and state = 'open' and head_sha = $3 and head_ref = $4 and base_ref = $5)`, store.Read)
var windowStateAnswer = store.NewStatement("delivery.windowStateAnswer", `update pull_request_window_facts
	set unread = array(select distinct u from unnest(unread || '{}'::text[]) u where not (u = any($3::text[])) order by u),
		unread_causes = (coalesce(unread_causes, '{}'::jsonb) - ('{}'::text[] || $3::text[] || '{}'::text[])) || coalesce(null::jsonb, '{}'::jsonb)
	where repo = $1 and number = $2 and ($4 = any(unread) or unread_causes ? $4)`, store.Write)
var windowParkableReads = store.NewStatement("delivery.windowParkableReads", `select l.number from pull_request_link_reads l where l.repo = lower($1) and l.due_at < 'infinity'
	and not exists (select from pull_request_heads h where lower(h.repo) = l.repo and h.number = l.number and h.state in ('open', 'merged'))`, store.Read)
var windowHeadsLock = store.NewStatement("delivery.windowHeadsLock", `
	select pg_advisory_xact_lock(key)
	from (select distinct `+refs.PullRequestHeadLockKeyPrefix+"$1"+refs.PullRequestHeadLockKeySuffix+` as key
		from unnest($2::bigint[]) as pr(number) order by key offset 0) keys`, store.Lock)
var windowLinkReadsPark = store.NewStatement("delivery.windowLinkReadsPark", `with locked as materialized (
	select l.number from pull_request_link_reads l where l.repo = lower($1) and l.due_at < 'infinity'
	and not exists (select from pull_request_heads h where lower(h.repo) = l.repo and h.number = l.number and h.state in ('open', 'merged'))
	and l.number = any($2::bigint[]) order by l.number for no key update of l)
	update pull_request_link_reads l set due_at = 'infinity' from locked where l.repo = lower($1) and l.number = locked.number`, store.Write)
var windowMoreLinkedNotify = store.NewStatement("delivery.windowMoreLinkedNotify", `select pg_notify($3, lower($1)) where exists (
	select from pull_request_link_reads l where l.repo = lower($1) and l.due_at <= $2 and exists (select from pull_request_heads h
		where lower(h.repo) = l.repo and h.number = l.number and h.state in ('open', 'merged')))`, store.Read)
var windowLinkReadAnswer = store.NewStatement("delivery.windowLinkReadAnswer", `with ended as (delete from pull_request_link_reads where repo = $1 and number = $2 and generation = $3 returning repo) select pg_notify($4, '') from ended`, store.Write)
var windowLinkReadRetry = store.NewStatement("delivery.windowLinkReadRetry", `update pull_request_link_reads set due_at = clock_timestamp() + $4::interval where repo = $1 and number = $2 and generation = $3 and due_at < 'infinity'`, store.Write)
var windowFactsLock = store.NewStatement("delivery.windowFactsLock", `select from pull_request_window_facts where repo = $1 and number = $2 for update`, store.Lock)
var windowLegacyVersionLock = store.NewStatement("delivery.windowLegacyVersionLock", `select version is not distinct from $4::bigint from pull_request_window_checks where repo = $1 and number = $2 and head_sha = $3 for update`, store.Lock)
var windowEventVersionLock = store.NewStatement("delivery.windowEventVersionLock", `select version is not distinct from $4::bigint from pull_request_event_window_checks where repo = $1 and number = $2 and head_sha = $3 for update`, store.Lock)
var windowLegacyMarkUnread = store.NewStatement("delivery.windowLegacyMarkUnread", `update pull_request_window_checks set unread = true where repo = $1 and number = $2 and head_sha = $3 and not unread`, store.Write)
var windowEventMarkUnread = store.NewStatement("delivery.windowEventMarkUnread", `update pull_request_event_window_checks set unread = true where repo = $1 and number = $2 and head_sha = $3 and not unread`, store.Write)
var windowLegacyChecksExists = store.NewStatement("delivery.windowLegacyChecksExists", `select exists (select from pull_request_window_checks where repo = $1 and number = $2 and head_sha = $3)`, store.Read)
var windowEventChecksExists = store.NewStatement("delivery.windowEventChecksExists", `select exists (select from pull_request_event_window_checks where repo = $1 and number = $2 and head_sha = $3)`, store.Read)

const windowChecksCauses = `(coalesce(unread_causes, '{}'::jsonb) - array(select k from jsonb_object_keys(coalesce(unread_causes, '{}'::jsonb)) k where starts_with(k, $4))) || case when $5::text is null then '{}'::jsonb else jsonb_build_object($3::text, $5::text) end`

var windowChecksCausesWrite = store.NewStatement("delivery.windowChecksCausesWrite", `update pull_request_window_facts set unread_causes = `+windowChecksCauses+` where repo = $1 and number = $2 and coalesce(unread_causes, '{}'::jsonb) is distinct from `+windowChecksCauses, store.Write)
var windowFencedReviewNotify = store.NewStatement("delivery.windowFencedReviewNotify", `select pg_notify($3, $1) where exists (select from pull_request_reviews r where r.repo = $1 and r.number = $2 and r.state in ('APPROVED', 'CHANGES_REQUESTED') and not r.write_access)
	and not exists (select from pull_request_window_facts where repo = $1 and number = $2 and $4 = any(unread))`, store.Read)
var windowFencedApprovalAsk = store.NewStatement("delivery.windowFencedApprovalAsk", `with asked as (update pull_request_window_facts set approval_check_asked_at = clock_timestamp() where repo = $1 and number = $2 and approval_check_asked_at is not null returning repo) select pg_notify($3, repo) from asked`, store.Write)
var windowUnreadLock = store.NewStatement("delivery.windowUnreadLock", `select updated_at < $3 from pull_request_window_facts where repo = $1 and number = $2 for update`, store.Lock)
var windowUnreadMark = store.NewStatement("delivery.windowUnreadMark", `update pull_request_window_facts
	set unread = array(select distinct u from unnest(unread || $3::text[]) u where not (u = any($4::text[])) order by u),
		unread_causes = (coalesce(unread_causes, '{}'::jsonb) - ($3::text[] || $4::text[] || '{}'::text[])) || coalesce($5::jsonb, '{}'::jsonb), updated_at = now()
	where repo = $1 and number = $2`, store.Write)

func AnswerWindowApprovalAsks(ctx context.Context, db any, args ...any) ([]int, error) {
	rows, err := store.RunOn(db).QueryStatement(ctx, windowApprovalAsksAnswer, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (int, error) {
		var number int
		err := row.Scan(&number)
		return number, err
	})
}

// MarkWindowApprovalsUnread hands marked each pull request as it is read, so a read that then fails
// still reports the ones before it.
func MarkWindowApprovalsUnread(ctx context.Context, db any, marked func(deliverydata.PullRequestKey), args ...any) error {
	rows, err := store.RunOn(db).QueryStatement(ctx, windowApprovalsMarkUnread, args...)
	if err != nil {
		return err
	}
	_, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (struct{}, error) {
		var pull deliverydata.PullRequestKey
		err := row.Scan(&pull.Repo, &pull.Number)
		if err == nil {
			marked(pull)
		}
		return struct{}{}, err
	})
	return err
}

func MarkWindowReviewsUnread(ctx context.Context, db any, args ...any) error {
	_, err := store.RunOn(db).ExecStatement(ctx, windowReviewsMarkUnread, args...)
	return err
}
func PruneWindowChecks(ctx context.Context, db any, legacy bool, args ...any) error {
	if legacy {
		_, err := store.RunOn(db).ExecStatement(ctx, windowLegacyChecksPrune, args...)
		return err
	}
	_, err := store.RunOn(db).ExecStatement(ctx, windowEventChecksPrune, args...)
	return err
}
func PruneClosedWindowRepairs(ctx context.Context, db any, repo string) error {
	_, err := store.RunOn(db).ExecStatement(ctx, windowClosedRepairsPrune, repo)
	return err
}
func WriteWindowRepository(ctx context.Context, db any, args ...any) error {
	_, err := store.RunOn(db).ExecStatement(ctx, windowRepositoryWrite, args...)
	return err
}
func InsertWindowPull(ctx context.Context, tx pgx.Tx, args ...any) (bool, error) {
	tag, err := windowPullInsert.Exec(ctx, tx, args...)
	return tag.RowsAffected() > 0, err
}
func LockWindowPull(ctx context.Context, tx pgx.Tx, args ...any) (older, queueBaseChanged, headApart bool, err error) {
	err = windowPullLock.QueryRow(ctx, tx, args...).Scan(&older, &queueBaseChanged, &headApart)
	return
}
func DeleteWindowReviews(ctx context.Context, tx pgx.Tx, repo string, number int) error {
	_, err := windowReviewsDelete.Exec(ctx, tx, repo, number)
	return err
}
func WriteWindowPull(ctx context.Context, tx pgx.Tx, args ...any) error {
	_, err := windowPullWrite.Exec(ctx, tx, args...)
	return err
}
func OweWindowClaimRetry(ctx context.Context, db any, args ...any) error {
	_, err := store.RunOn(db).ExecStatement(ctx, windowClaimRetry, args...)
	return err
}
func MarkApartWindowUnread(ctx context.Context, db any, args ...any) (bool, error) {
	var marked bool
	err := store.RunOn(db).QueryRowStatement(ctx, windowApartMarkUnread, args...).Scan(&marked)
	return marked, err
}
func NotifyWindowHeadAnswer(ctx context.Context, db any, args ...any) error {
	_, err := store.RunOn(db).ExecStatement(ctx, windowHeadAnswerNotify, args...)
	return err
}
func AnswerWindowState(ctx context.Context, db any, args ...any) error {
	_, err := store.RunOn(db).ExecStatement(ctx, windowStateAnswer, args...)
	return err
}
func ParkableWindowLinkReads(ctx context.Context, tx pgx.Tx, repo string) ([]int64, error) {
	rows, err := windowParkableReads.Query(ctx, tx, repo)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (int64, error) {
		var number int64
		err := row.Scan(&number)
		return number, err
	})
}
func LockParkableWindowHeads(ctx context.Context, tx pgx.Tx, repo string, numbers []int64) error {
	return windowHeadsLock.ExecLockWait(ctx, tx, repo, numbers)
}
func ParkWindowLinkReads(ctx context.Context, tx pgx.Tx, repo string, numbers []int64) error {
	_, err := windowLinkReadsPark.Exec(ctx, tx, repo, numbers)
	return err
}
func NotifyMoreWindowLinked(ctx context.Context, db any, args ...any) error {
	_, err := store.RunOn(db).ExecStatement(ctx, windowMoreLinkedNotify, args...)
	return err
}
func AnswerWindowLinkRead(ctx context.Context, db any, answered bool, args ...any) error {
	if answered {
		_, err := store.RunOn(db).ExecStatement(ctx, windowLinkReadAnswer, args...)
		return err
	}
	_, err := store.RunOn(db).ExecStatement(ctx, windowLinkReadRetry, args...)
	return err
}
func LockWindowFacts(ctx context.Context, tx pgx.Tx, repo string, number int) error {
	return windowFactsLock.ExecLockWait(ctx, tx, repo, number)
}
func LockWindowChecksVersion(ctx context.Context, tx pgx.Tx, held deliverydata.WindowChecksRow, args ...any) (found, unchanged bool, err error) {
	if held.Legacy {
		err = windowLegacyVersionLock.QueryRow(ctx, tx, args...).Scan(&unchanged)
	} else {
		err = windowEventVersionLock.QueryRow(ctx, tx, args...).Scan(&unchanged)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return false, false, nil
	}
	return err == nil, unchanged, err
}
func MarkWindowChecksUnread(ctx context.Context, tx pgx.Tx, legacy bool, args ...any) error {
	if legacy {
		_, err := windowLegacyMarkUnread.Exec(ctx, tx, args...)
		return err
	}
	_, err := windowEventMarkUnread.Exec(ctx, tx, args...)
	return err
}
func WindowChecksExists(ctx context.Context, tx pgx.Tx, legacy bool, args ...any) (bool, error) {
	var exists bool
	var err error
	if legacy {
		err = windowLegacyChecksExists.QueryRow(ctx, tx, args...).Scan(&exists)
	} else {
		err = windowEventChecksExists.QueryRow(ctx, tx, args...).Scan(&exists)
	}
	return exists, err
}
func WriteWindowChecksCauses(ctx context.Context, tx pgx.Tx, args ...any) error {
	_, err := windowChecksCausesWrite.Exec(ctx, tx, args...)
	return err
}
func NotifyFencedWindowReview(ctx context.Context, tx pgx.Tx, args ...any) error {
	_, err := windowFencedReviewNotify.Exec(ctx, tx, args...)
	return err
}
func AskFencedWindowApproval(ctx context.Context, tx pgx.Tx, args ...any) error {
	_, err := windowFencedApprovalAsk.Exec(ctx, tx, args...)
	return err
}
func LockWindowUnread(ctx context.Context, tx pgx.Tx, repo string, number int, started time.Time) (found, older bool, err error) {
	err = windowUnreadLock.QueryRow(ctx, tx, repo, number, started).Scan(&older)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, false, nil
	}
	return err == nil, older, err
}
func MarkWindowUnread(ctx context.Context, tx pgx.Tx, args ...any) error {
	_, err := windowUnreadMark.Exec(ctx, tx, args...)
	return err
}
