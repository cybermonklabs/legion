package deliverystore

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverydata"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const windowReadinessLandingMembers = `select (member->>'number')::int as number, member->>'head' as head
	from merge_bot_stagings st cross join lateral jsonb_array_elements(st.members) member
	where st.repo = $1 and st.ended_at is null and st.verdict in ('passed', 'lands')`
const readinessPolicyLockKey = `hashtextextended('merge-window-readiness-policy:' || $1, 0)`

var windowReadinessChecksLock = store.NewStatement("delivery.windowReadinessChecksLock", `select pg_advisory_xact_lock(hashtextextended('merge-window-readiness-check:' || $1 || ':' || $2, 0))`, store.Lock)
var windowReadinessChecksWrite = store.NewStatement("delivery.windowReadinessChecksWrite", `insert into merge_window_readiness_check_runs (repo, sha, name, app, recorded_at, witness)
	select $1, item->>'sha', item->>'context', coalesce((item->>'app')::bigint, 0), clock_timestamp(), item
	from jsonb_array_elements($2::jsonb) as checks(item)
	on conflict (repo, sha, name, app) do update set recorded_at = excluded.recorded_at, witness = excluded.witness`, store.Write)
var windowReadinessCheckRead = store.NewStatement("delivery.windowReadinessCheckRead", `select witness from merge_window_readiness_check_runs where repo = $1 and sha = $2 and name = $3 and app = $4`, store.Read)
var windowReadinessChecksRead = store.NewStatement("delivery.windowReadinessChecksRead", `select witness from merge_window_readiness_check_runs where repo = $1 and sha in ($2, $3) order by sha, name, app`, store.Read)
var windowReadinessChecksPrune = store.NewStatement("delivery.windowReadinessChecksPrune", `delete from merge_window_readiness_check_runs where repo = $1 and recorded_at < clock_timestamp() - $2::interval`, store.Write)
var windowReadinessPolicyLock = store.NewStatement("delivery.windowReadinessPolicyLock", `select pg_advisory_xact_lock(`+readinessPolicyLockKey+`)`, store.Lock)
var windowReadinessPolicyLockShared = store.NewStatement("delivery.windowReadinessPolicyLockShared", `select pg_advisory_xact_lock_shared(`+readinessPolicyLockKey+`)`, store.Lock)
var windowReadinessPolicyWrite = store.NewStatement("delivery.windowReadinessPolicyWrite", `insert into merge_window_readiness_policy_fences (repo, ruleset_id, recorded_at, witness)
	values ($1, $2, clock_timestamp(), $3)
	on conflict (repo, ruleset_id) do update set recorded_at = excluded.recorded_at, witness = excluded.witness
	where (merge_window_readiness_policy_fences.witness->>'updated_at')::timestamptz <= (excluded.witness->>'updated_at')::timestamptz
		or excluded.witness->>'action' = 'deleted'`, store.Write)
var windowReadinessPoliciesRead = store.NewStatement("delivery.windowReadinessPoliciesRead", `select witness, recorded_at from merge_window_readiness_policy_fences where repo = $1`, store.Read)
var windowReadinessBaseRecorded = store.NewStatement("delivery.windowReadinessBaseRecorded", `select exists(select from merge_window_repositories where repo = $1 and default_branch = $2 and base_sha = $3)`, store.Read)
var windowReadinessNotifyLanding = store.NewStatement("delivery.windowReadinessNotifyLanding", `select pg_notify($2, $1) where exists (`+windowReadinessLandingMembers+`)`, store.Read)
var windowReadinessLockForInvalidate = store.NewStatement("delivery.windowReadinessLockForInvalidate", `select f.number, f.head_sha, v.observation, f.github_readiness_fence,
	proof.verified, case when proof.bootstrap then w.required_checks end, case when proof.bootstrap then w.required_check_apps end
	from pull_request_window_facts f
	cross join lateral (select f.github_readiness->>'head' as head, coalesce(f.github_readiness->>'merge_commit', f.github_readiness->'merge_checks'->>'commit') as merge_commit) as seen
	cross join lateral (select case when $5 = '' or $4 in (seen.head, seen.merge_commit) then f.github_readiness end as observation) v
	left join merge_window_repositories w on $5 <> '' and w.repo = f.repo
	cross join (select max(recorded_at) as at from merge_window_readiness_policy_fences where repo = $1 and $5 <> '') witness
	cross join lateral (select coalesce(v.observation->'rules'->>'ref' = w.default_branch and ((v.observation->'rules'->>'policy_at')::timestamptz is not distinct from witness.at), false) as verified,
		(f.github_readiness is null and witness.at is null and w.merge_queue is not null and exists (
			select from pull_request_heads h where lower(h.repo) = lower(f.repo) and h.number = f.number and h.head_sha = f.head_sha and h.base_ref = w.default_branch and h.state = 'open')) as bootstrap) proof
	where f.repo = $1 and ($2 = 0 or f.number = $2) and ($3 = '' or f.github_readiness->>'base_ref' = $3)
		and ($4 = '' or $4 in (f.head_sha, seen.head, seen.merge_commit))
		and ($5 = '' or (v.observation->>'non_candidate' is distinct from 'true' and
			case when proof.verified then v.observation->'rules'->'required' ? $5 when proof.bootstrap then $5 = any(w.required_checks) else true end))
	order by f.number for update of f`, store.Lock)
var windowReadinessSettlementRead = store.NewStatement("delivery.windowReadinessSettlementRead", `select (select settlement from pull_request_window_checks where repo = $1 and number = $2 and head_sha = $3)`, store.Read)
var windowReadinessInvalidateWrite = store.NewStatement("delivery.windowReadinessInvalidateWrite", `update pull_request_window_facts set github_readiness = $3, github_readiness_fence = $4,
	github_readiness_invalidated_at = case when $5 then clock_timestamp() else github_readiness_invalidated_at end where repo = $1 and number = $2`, store.Write)
var windowReadinessNotifyBoth = store.NewStatement("delivery.windowReadinessNotifyBoth", `select pg_notify($1, $2), pg_notify($3, $2)`, store.Read)
var windowReadinessReviewFencesRead = store.NewStatement("delivery.windowReadinessReviewFencesRead", `select number, github_readiness_fence->'dismissals', github_readiness_fence->'change_requests'
	from pull_request_window_facts where repo = $1 and github_readiness_fence ?| array['dismissals', 'change_requests']`, store.Read)
var windowReadinessRepairsRead = store.NewStatement("delivery.windowReadinessRepairsRead", `with landing as (`+windowReadinessLandingMembers+`)
	select f.number, l.number is not null as landing, coalesce(w.default_branch, '') from pull_request_window_facts f
	join pull_request_heads h on lower(h.repo) = lower(f.repo) and h.number = f.number and h.state = 'open'
	left join merge_window_repositories w on w.repo = f.repo
	left join landing l on l.number = f.number and l.head = h.head_sha
	where f.repo = $1 and (f.github_readiness_invalidated_at >= coalesce((f.github_readiness->>'read_at')::timestamptz, '-infinity')
		or f.github_readiness_fence->>'retry' = 'true' or l.number is not null and h.base_ref = w.default_branch and (
			f.github_readiness->>'base' is distinct from w.base_sha or f.github_readiness->>'conflict' = 'UNKNOWN'))
	order by landing desc, (f.github_readiness->>'read_at')::timestamptz nulls first, f.number limit $2`, store.Read)
var windowReadinessComplete = store.NewStatement("delivery.windowReadinessComplete", `update merge_window_repositories set github_readiness_complete_at = $2
	where repo = $1 and (github_readiness_complete_at is null or github_readiness_complete_at < $2)`, store.Write)
var windowReadinessSubjectLock = store.NewStatement("delivery.windowReadinessSubjectLock", `select f.github_readiness, f.github_readiness_fence, f.github_readiness_invalidated_at, c.settlement, c.version,
	(select max(x.recorded_at) from merge_window_readiness_policy_fences x where x.repo = f.repo)
	from pull_request_window_facts f left join pull_request_window_checks c on c.repo = f.repo and c.number = f.number and c.head_sha = $3 and not c.unread
	where f.repo = $1 and f.number = $2 for update of f`, store.Lock)
var windowReadinessSubjectWrite = store.NewStatement("delivery.windowReadinessSubjectWrite", `with checks as materialized (
		select $3 = '' or $4::bigint is not distinct from (select version from pull_request_window_checks where repo = $1 and number = $2 and head_sha = $3 and not unread) as unchanged
	), written as (
		update pull_request_window_facts f set github_readiness = $5, github_readiness_fence = $6 from checks
		where f.repo = $1 and f.number = $2 and checks.unchanged and (f.github_readiness is distinct from $5 or f.github_readiness_fence is distinct from $6)
	) select unchanged from checks`, store.Write)

func LockWindowReadinessChecks(ctx context.Context, tx pgx.Tx, repo, sha string) error {
	return windowReadinessChecksLock.ExecLockWait(ctx, tx, repo, sha)
}
func WriteWindowReadinessChecks(ctx context.Context, tx pgx.Tx, repo string, checks any) error {
	_, err := windowReadinessChecksWrite.Exec(ctx, tx, repo, checks)
	return err
}
func ReadWindowReadinessCheck(ctx context.Context, tx pgx.Tx, repo, sha, name string, app int64) (json.RawMessage, bool, error) {
	var raw json.RawMessage
	err := windowReadinessCheckRead.QueryRow(ctx, tx, repo, sha, name, app).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	return raw, err == nil, err
}
func ReadWindowReadinessChecks(ctx context.Context, tx pgx.Tx, repo, a, b string) ([]json.RawMessage, error) {
	rows, err := windowReadinessChecksRead.Query(ctx, tx, repo, a, b)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (json.RawMessage, error) {
		var raw json.RawMessage
		err := row.Scan(&raw)
		return raw, err
	})
}
func PruneWindowReadinessChecks(ctx context.Context, db any, repo string, keep time.Duration) error {
	return Do(ctx, db, func(tx pgx.Tx) error { _, err := windowReadinessChecksPrune.Exec(ctx, tx, repo, keep); return err })
}
func LockWindowReadinessPolicy(ctx context.Context, tx pgx.Tx, repo string) error {
	return windowReadinessPolicyLock.ExecLockWait(ctx, tx, repo)
}
func LockWindowReadinessPolicyShared(ctx context.Context, tx pgx.Tx, repo string) error {
	return windowReadinessPolicyLockShared.ExecLockWait(ctx, tx, repo)
}
func WriteWindowReadinessPolicy(ctx context.Context, tx pgx.Tx, repo string, id int64, witness any) error {
	_, err := windowReadinessPolicyWrite.Exec(ctx, tx, repo, id, witness)
	return err
}
func ReadWindowReadinessPolicies(ctx context.Context, db any, repo string) ([]deliverydata.WindowPolicyRow, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) ([]deliverydata.WindowPolicyRow, error) {
		rows, err := windowReadinessPoliciesRead.Query(ctx, tx, repo)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, func(row pgx.CollectableRow) (deliverydata.WindowPolicyRow, error) {
			var r deliverydata.WindowPolicyRow
			err := row.Scan(&r.Witness, &r.RecordedAt)
			return r, err
		})
	})
}
func WindowReadinessBaseRecorded(ctx context.Context, tx pgx.Tx, repo, branch, sha string) (bool, error) {
	var recorded bool
	err := windowReadinessBaseRecorded.QueryRow(ctx, tx, repo, branch, sha).Scan(&recorded)
	return recorded, err
}
func NotifyWindowReadinessLanding(ctx context.Context, tx pgx.Tx, repo, channel string) error {
	_, err := windowReadinessNotifyLanding.Exec(ctx, tx, repo, channel)
	return err
}
func LockWindowReadinessForInvalidate(ctx context.Context, tx pgx.Tx, repo string, number int, branch, sha, contextName string) ([]deliverydata.WindowReadinessRow, error) {
	rows, err := windowReadinessLockForInvalidate.Query(ctx, tx, repo, number, branch, sha, contextName)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (deliverydata.WindowReadinessRow, error) {
		var r deliverydata.WindowReadinessRow
		err := row.Scan(&r.Number, &r.Head, &r.Observation, &r.Fence, &r.Verified, &r.Required, &r.Apps)
		return r, err
	})
}
func ReadWindowReadinessSettlement(ctx context.Context, tx pgx.Tx, repo string, number int, head string) ([]byte, error) {
	var settlement []byte
	err := windowReadinessSettlementRead.QueryRow(ctx, tx, repo, number, head).Scan(&settlement)
	return settlement, err
}
func WriteWindowReadinessInvalidation(ctx context.Context, tx pgx.Tx, repo string, number int, observation, fence any, invalidate bool) error {
	_, err := windowReadinessInvalidateWrite.Exec(ctx, tx, repo, number, observation, fence, invalidate)
	return err
}
func NotifyWindowReadinessBoth(ctx context.Context, tx pgx.Tx, first, repo, second string) error {
	_, err := windowReadinessNotifyBoth.Exec(ctx, tx, first, repo, second)
	return err
}
func ReadWindowReadinessReviewFences(ctx context.Context, db any, repo string) ([]deliverydata.WindowReviewFenceRow, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) ([]deliverydata.WindowReviewFenceRow, error) {
		rows, err := windowReadinessReviewFencesRead.Query(ctx, tx, repo)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, func(row pgx.CollectableRow) (deliverydata.WindowReviewFenceRow, error) {
			var r deliverydata.WindowReviewFenceRow
			err := row.Scan(&r.Number, &r.Dismissals, &r.Requests)
			return r, err
		})
	})
}
func ReadWindowReadinessRepairs(ctx context.Context, db any, repo string, limit int) ([]deliverydata.WindowReadinessRepair, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) ([]deliverydata.WindowReadinessRepair, error) {
		rows, err := windowReadinessRepairsRead.Query(ctx, tx, repo, limit)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, func(row pgx.CollectableRow) (deliverydata.WindowReadinessRepair, error) {
			var r deliverydata.WindowReadinessRepair
			err := row.Scan(&r.Number, &r.Landing, &r.Trunk)
			return r, err
		})
	})
}
func CompleteWindowReadiness(ctx context.Context, db any, repo string, started time.Time) (bool, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) (bool, error) {
		tag, err := windowReadinessComplete.Exec(ctx, tx, repo, started)
		return tag.RowsAffected() > 0, err
	})
}
func LockWindowReadinessSubject(ctx context.Context, tx pgx.Tx, repo string, number int, checkHead string) (deliverydata.WindowReadinessHeld, error) {
	var r deliverydata.WindowReadinessHeld
	err := windowReadinessSubjectLock.QueryRow(ctx, tx, repo, number, checkHead).Scan(&r.Observation, &r.Fence, &r.Invalidated, &r.Settlement, &r.CheckVersion, &r.PolicyAt)
	return r, err
}
func WriteWindowReadinessSubject(ctx context.Context, tx pgx.Tx, repo string, number int, checkedHead string, checkVersion *int64, observation, fence any) (bool, error) {
	var unchanged bool
	err := windowReadinessSubjectWrite.QueryRow(ctx, tx, repo, number, checkedHead, checkVersion, observation, fence).Scan(&unchanged)
	return unchanged, err
}
