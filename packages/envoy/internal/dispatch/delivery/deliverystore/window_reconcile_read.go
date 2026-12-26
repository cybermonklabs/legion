package deliverystore

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverydata"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var windowRefreshDue = store.NewStatement("delivery.windowRefreshDue", `select exists (select from pull_request_window_facts where repo = $1 and queue_request is not null)
	and not exists (select from pull_request_window_facts where repo = $1 and queue_retry_at > clock_timestamp()),
	array(select distinct r.number from pull_request_reviews r where r.repo = $1 and r.state in ('APPROVED', 'CHANGES_REQUESTED') and not r.write_access
		and not exists (select from pull_request_window_facts f where f.repo = r.repo and f.number = r.number and $2 = any(f.unread))
		and not exists (select from pull_request_heads h where lower(h.repo) = lower(r.repo) and h.number = r.number and h.state <> 'open') order by r.number)`, store.Read)
var windowApprovalAsksRead = store.NewStatement("delivery.windowApprovalAsksRead", `select f.number, f.approval_check_asked_at from pull_request_window_facts f
	where f.repo = $1 and f.approval_check_asked_at is not null and not exists (select from pull_request_heads h where lower(h.repo) = lower(f.repo) and h.number = f.number and h.state <> 'open') order by f.number`, store.Read)
var windowRepositoryOrder = store.NewStatement("delivery.windowRepositoryOrder", `select configured.repo from unnest($1::text[]) with ordinality as configured(repo, position)
	left join merge_window_reconcile_attempts attempts on attempts.repo = configured.repo order by attempts.first_at nulls first, configured.position`, store.Read)
var windowRepositoryPrior = store.NewStatement("delivery.windowRepositoryPrior", `select base_sha, code_owners_owed, coalesce(base_moved_at >= complete_read_at, complete_read_at is null),
	mergeable_unknown_base, mergeable_unknown_reads from merge_window_repositories where repo = $1`, store.Read)
var windowMergeableUnknown = store.NewStatement("delivery.windowMergeableUnknown", `select exists (select from pull_request_heads h
	join pull_request_window_facts f on f.repo = $1 and f.number = h.number where lower(h.repo) = lower($1) and h.state = 'open' and f.head_sha = h.head_sha
		and f.mergeable_read_at >= $2 and f.mergeable_head is distinct from f.head_sha and f.conflicting_head is distinct from f.head_sha)`, store.Read)
var windowClockRead = store.NewStatement("delivery.windowClockRead", `select clock_timestamp()`, store.Read)
var windowReviewsUnread = store.NewStatement("delivery.windowReviewsUnread", `select coalesce(bool_or($3 = any(unread)), false) from pull_request_window_facts where repo = $1 and number = $2`, store.Read)

const windowCheckModeSelect = `select number from pull_request_window_facts where repo = $1 and $3 = any(unread)
	union select f.number from pull_request_window_facts f
	join pull_request_heads h on lower(h.repo) = lower(f.repo) and h.number = f.number and h.state = 'open'
	where f.repo = $1 and (f.approval_check_run_id is not null and (f.approval_check_head is distinct from h.head_sha or f.approval_check_name is distinct from $4)
		or exists (select from pull_request_serving_window_checks c
			cross join jsonb_array_elements(case jsonb_typeof(c.settlement->'check_runs') when 'array' then c.settlement->'check_runs' else '[]' end) run
			where c.repo = f.repo and c.number = f.number and c.head_sha = h.head_sha and run->>'name' = $4
				and not coalesce(f.approval_check_head = h.head_sha and f.approval_check_name = $4
					and f.approval_check_run_id = (run->>'id')::bigint
					and f.approval_check_conclusion is not distinct from run->>'conclusion', false)))`

var windowRetainedRead = store.NewStatement("delivery.windowRetainedRead", `select number from pull_request_reviews where repo = $1 and state = 'APPROVED'
	union select number from pull_request_window_facts where repo = $1 and (queued or $2 = any(unread))
	union select number from (`+windowCheckModeSelect+`) checks where $5
	union select number from pull_request_heads where $6 and lower(repo) = lower($1) and state = 'open'
	except select number from pull_request_heads where lower(repo) = lower($1) and state <> 'open' order by number`, store.Read)
var windowHeadDifference = store.NewStatement("delivery.windowHeadDifference", `select h.head_sha <> $3 or h.head_ref <> $4 or h.base_ref <> $5
	or ($6 and merge_bot_claimed_issue(h, $7::timestamptz) is null),
	exists (select from pull_request_link_reads l where l.repo = lower($1) and l.number = $2)
	from pull_request_heads h where lower(h.repo) = lower($1) and h.number = $2 and h.state = 'open' limit 1`, store.Read)
var windowLinkReads = store.NewStatement("delivery.windowLinkReads", `select l.repo, l.number, l.generation, case when h.state = 'open' then h.repo else '' end
	from pull_request_link_reads l join lateral (select h.repo, h.state from pull_request_heads h
		where lower(h.repo) = l.repo and h.number = l.number and h.state in ('open', 'merged')
		order by (h.state = 'open') desc limit 1) h on true
	where l.repo = lower($1) and l.due_at < 'infinity' and l.due_at <= case when $3 then 'infinity'::timestamptz else $2 end
	order by l.due_at, l.generation limit $4`, store.Read)
var windowLegacyChecksVersion = store.NewStatement("delivery.windowLegacyChecksVersion", `select version from pull_request_window_checks where repo = $1 and number = $2 and head_sha = $3`, store.Read)
var windowEventChecksVersion = store.NewStatement("delivery.windowEventChecksVersion", `select version from pull_request_event_window_checks where repo = $1 and number = $2 and head_sha = $3`, store.Read)

func ReadWindowRefreshDue(ctx context.Context, db any, repo, unread string) (bool, []int, error) {
	var queue bool
	var approvals []int
	err := store.RunOn(db).QueryRowStatement(ctx, windowRefreshDue, repo, unread).Scan(&queue, &approvals)
	return queue, approvals, err
}
func ReadWindowApprovalAsks(ctx context.Context, db any, repo string) ([]deliverydata.WindowApprovalAsk, error) {
	rows, err := store.RunOn(db).QueryStatement(ctx, windowApprovalAsksRead, repo)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (deliverydata.WindowApprovalAsk, error) {
		var a deliverydata.WindowApprovalAsk
		err := row.Scan(&a.Number, &a.At)
		return a, err
	})
}
func WindowRepositoriesByAttempt(ctx context.Context, db any, repos []string) ([]string, error) {
	rows, err := store.RunOn(db).QueryStatement(ctx, windowRepositoryOrder, repos)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
		var repo string
		err := row.Scan(&repo)
		return repo, err
	})
}
func ReadWindowRepositoryPrior(ctx context.Context, db any, repo string) (prior string, codeOwnersOwed, baseMoved bool, unknownBase *string, unknownReads int64, err error) {
	err = store.RunOn(db).QueryRowStatement(ctx, windowRepositoryPrior, repo).Scan(&prior, &codeOwnersOwed, &baseMoved, &unknownBase, &unknownReads)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", true, false, nil, 0, nil
	}
	return prior, codeOwnersOwed, baseMoved, unknownBase, unknownReads, err
}
func WindowMergeableUnknown(ctx context.Context, db any, repo string, started time.Time) (bool, error) {
	var unknown bool
	err := store.RunOn(db).QueryRowStatement(ctx, windowMergeableUnknown, repo, started).Scan(&unknown)
	return unknown, err
}
func WindowClock(ctx context.Context, db any) (time.Time, error) {
	var now time.Time
	err := store.RunOn(db).QueryRowStatement(ctx, windowClockRead).Scan(&now)
	return now, err
}
func WindowReviewsUnread(ctx context.Context, db any, args ...any) (bool, error) {
	var marked bool
	err := store.RunOn(db).QueryRowStatement(ctx, windowReviewsUnread, args...).Scan(&marked)
	return marked, err
}
func ReadRetainedWindowHeads(ctx context.Context, db any, repo, reviewsUnread, checkUnread, checkName string, checkMode, every bool) ([]int, error) {
	rows, err := store.RunOn(db).QueryStatement(ctx, windowRetainedRead, repo, reviewsUnread, checkUnread, checkName, checkMode, every)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (int, error) {
		var number int
		err := row.Scan(&number)
		return number, err
	})
}
func WindowHeadDifference(ctx context.Context, db any, args ...any) (stored, differs, linkOwed bool, err error) {
	err = store.RunOn(db).QueryRowStatement(ctx, windowHeadDifference, args...).Scan(&differs, &linkOwed)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, false, false, nil
	}
	return err == nil, differs, linkOwed, err
}
func ReadWindowLinkedHeads(ctx context.Context, db any, args ...any) ([]deliverydata.WindowLinkRead, error) {
	rows, err := store.RunOn(db).QueryStatement(ctx, windowLinkReads, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (deliverydata.WindowLinkRead, error) {
		var r deliverydata.WindowLinkRead
		err := row.Scan(&r.Repo, &r.Number, &r.Generation, &r.HeadRepo)
		return r, err
	})
}
func ReadWindowChecksVersion(ctx context.Context, db any, repo string, number int, head string, legacy bool) (deliverydata.WindowChecksRow, error) {
	r := deliverydata.WindowChecksRow{Legacy: legacy}
	var err error
	if legacy {
		err = store.RunOn(db).QueryRowStatement(ctx, windowLegacyChecksVersion, repo, number, head).Scan(&r.Version)
	} else {
		err = store.RunOn(db).QueryRowStatement(ctx, windowEventChecksVersion, repo, number, head).Scan(&r.Version)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return r, nil
	}
	r.Found = err == nil
	return r, err
}
