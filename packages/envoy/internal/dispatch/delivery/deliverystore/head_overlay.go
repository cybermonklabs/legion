package deliverystore

import (
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverydata"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const headLaidColumns = `head_sha, base_ref, state, issue_key, event_at, checked_at, head_ref, merge_commit_sha, merged_at, attribution_rule, attribution_complete, read_via`

const storedHeadsRelation = `pull_request_heads (repo, number, ` + headLaidColumns + `, ci_read_whole_sha) as not materialized (
		select repo, number, ` + headLaidColumns + `, ci_read_whole_sha from public.pull_request_heads)`
const storedHeadsWith = "with recursive " + storedHeadsRelation + "\n"

const answerParameters2 = `answers as materialized (select
	$2::text[] as repo, $3::integer[] as number, $4::text[] as head_sha, $5::text[] as base_ref,
	$6::text[] as state, $7::text[] as issue_key, $8::boolean[] as attribution_complete,
	$9::timestamptz[] as event_at, $10::timestamptz[] as checked_at,
	$11::boolean[] as has_event_at, $12::boolean[] as has_checked_at,
	$13::text[] as head_ref, $14::text[] as merge_commit_sha,
	$15::timestamptz[] as merged_at, $16::boolean[] as has_merged_at,
	$17::integer[] as attribution_rule, $18::boolean[] as has_merge_commit,
	$19::integer[] as head_code, $20::integer[] as state_code,
	$21::text[] as read_via, $22::boolean[] as has_read_via), `
const answerParameters3 = `answers as materialized (select
	$3::text[] as repo, $4::integer[] as number, $5::text[] as head_sha, $6::text[] as base_ref,
	$7::text[] as state, $8::text[] as issue_key, $9::boolean[] as attribution_complete,
	$10::timestamptz[] as event_at, $11::timestamptz[] as checked_at,
	$12::boolean[] as has_event_at, $13::boolean[] as has_checked_at,
	$14::text[] as head_ref, $15::text[] as merge_commit_sha,
	$16::timestamptz[] as merged_at, $17::boolean[] as has_merged_at,
	$18::integer[] as attribution_rule, $19::boolean[] as has_merge_commit,
	$20::integer[] as head_code, $21::integer[] as state_code,
	$22::text[] as read_via, $23::boolean[] as has_read_via), `
const answerParameters4 = `answers as materialized (select
	$4::text[] as repo, $5::integer[] as number, $6::text[] as head_sha, $7::text[] as base_ref,
	$8::text[] as state, $9::text[] as issue_key, $10::boolean[] as attribution_complete,
	$11::timestamptz[] as event_at, $12::timestamptz[] as checked_at,
	$13::boolean[] as has_event_at, $14::boolean[] as has_checked_at,
	$15::text[] as head_ref, $16::text[] as merge_commit_sha,
	$17::timestamptz[] as merged_at, $18::boolean[] as has_merged_at,
	$19::integer[] as attribution_rule, $20::boolean[] as has_merge_commit,
	$21::integer[] as head_code, $22::integer[] as state_code,
	$23::text[] as read_via, $24::boolean[] as has_read_via), `

const answerRepo = `(select answers.repo from answers)`
const answerNumber = `(select answers.number from answers)`
const answerHead = `(select answers.head_sha from answers)`
const answerBase = `(select answers.base_ref from answers)`
const answerState = `(select answers.state from answers)`
const answerIssue = `(select answers.issue_key from answers)`
const answerComplete = `(select answers.attribution_complete from answers)`
const answerEvent = `(select answers.event_at from answers)`
const answerHasEvent = `(select answers.has_event_at from answers)`
const answerChecked = `(select answers.checked_at from answers)`
const answerHasChecked = `(select answers.has_checked_at from answers)`
const answerRef = `(select answers.head_ref from answers)`
const answerMerge = `(select answers.merge_commit_sha from answers)`
const answerMergedAt = `(select answers.merged_at from answers)`
const answerHasMergedAt = `(select answers.has_merged_at from answers)`
const answerRule = `(select answers.attribution_rule from answers)`
const answerHasMerge = `(select answers.has_merge_commit from answers)`
const answerHeadCode = `(select answers.head_code from answers)`
const answerStateCode = `(select answers.state_code from answers)`
const answerVia = `(select answers.read_via from answers)`
const answerHasVia = `(select answers.has_read_via from answers)`

const answeredHeadPlaces = `answered_heads as (
	select answer.*, row_number() over pull as step,
		lead(answer.place, 1, 0::bigint) over pull as next_place
	from unnest(` + answerRepo + `, ` + answerNumber + `) with ordinality as answer (repo, number, place)
	window pull as (partition by lower(answer.repo), answer.number order by answer.place)
), `
const relevantAnsweredPulls = `kept_pulls as materialized (
	select distinct lower(answer.repo) as repo, answer.number
	from unnest(` + answerRepo + `, ` + answerNumber + `, ` + answerHead + `) with ordinality as answer (repo, number, head_sha, place)
	where lower(answer.repo) = lower($1) and answer.head_sha = $2
		or (lower(answer.repo), answer.number) in (
			select lower(repo), number from public.pull_request_heads where lower(repo) = lower($1) and head_sha = $2)
), `

var allHeadAnswers = store.NewFragment("kept", "true")
var relevantHeadAnswers = store.NewFragment("kept", `(lower(answer.repo), answer.number) in (select pull.repo, pull.number from kept_pulls pull)`)

const headWriteApplies = `(excluded.event_at is null or stored.event_at is null or excluded.event_at >= stored.event_at)`
const overlayGuard = headWriteApplies + ` and not (stored.state_code = ` + string(rune('0'+deliverydata.HeadStateMergedCode)) + ` and not excluded.state_code = ` + string(rune('0'+deliverydata.HeadStateMergedCode)) + `)`
const overlayConflict = `(excluded.event_at = stored.event_at and not excluded.state_code = ` + string(rune('0'+deliverydata.HeadStateMergedCode)) + ` and (excluded.head_code <> stored.head_code or excluded.state_code <> stored.state_code))`
const overlayApplies = `(` + overlayGuard + `)`

const answeredHeadFold = `answer_places as materialized (
	select array_agg(answer.next_place order by answer.place) as next_places from answered_heads answer
), laid_heads (repo, number, next_place, found, head_code, state_code, ` + headLaidColumns + `,
	stored_head_sha, stored_base_ref, stored_state, stored_issue_key, stored_head_ref, stored_merge_commit_sha, stored_read_via, ci_read_whole_sha) as (
	select coalesce(stored.repo, answer.repo), answer.number, answer.place, stored.repo is not null,
		coalesce((select code.head_code from unnest(` + answerHead + `, ` + answerHeadCode + `) as code (head_sha, head_code)
			where code.head_sha = stored.head_sha limit 1), 0),
		case stored.state when 'open' then ` + string(rune('0'+deliverydata.HeadStateOpenCode)) + ` when 'closed' then ` + string(rune('0'+deliverydata.HeadStateClosedCode)) + ` when 'merged' then ` + string(rune('0'+deliverydata.HeadStateMergedCode)) + ` else 0 end,
		0::bigint, 0::bigint, 0::bigint, 0::bigint, stored.event_at, stored.checked_at,
		0::bigint, 0::bigint, stored.merged_at, stored.attribution_rule, stored.attribution_complete, 0::bigint,
		stored.head_sha, stored.base_ref, stored.state, stored.issue_key, stored.head_ref, stored.merge_commit_sha, stored.read_via, stored.ci_read_whole_sha
	from answered_heads answer
	left join lateral (
		select spelled.* from public.pull_request_heads spelled
		where lower(spelled.repo) = lower(answer.repo) and spelled.number = answer.number
		order by spelled.repo limit 1
	) stored on true
	where answer.step = 1 and {{kept}}
	union all
	select stored.repo, stored.number, (select places.next_places from answer_places places)[stored.next_place], true,
		case when not stored.found then excluded.head_code when ` + overlayApplies + ` then excluded.head_code else stored.head_code end,
		case when not stored.found then excluded.state_code when ` + overlayApplies + ` then excluded.state_code else stored.state_code end,
		case when not stored.found then excluded.head_sha when ` + overlayApplies + ` then excluded.head_sha else stored.head_sha end,
		case when not stored.found then excluded.base_ref when ` + overlayApplies + ` then excluded.base_ref else stored.base_ref end,
		case when not stored.found then excluded.state when ` + overlayApplies + ` then excluded.state else stored.state end,
		case when not stored.found then excluded.issue_key when ` + overlayApplies + ` then case when excluded.attribution_complete then excluded.issue_key else stored.issue_key end else stored.issue_key end,
		case when not stored.found then excluded.event_at when ` + overlayApplies + ` then coalesce(excluded.event_at, stored.event_at) else stored.event_at end,
		case when not stored.found then excluded.checked_at when ` + overlayApplies + ` then case when ` + overlayConflict + ` then null else excluded.checked_at end else stored.checked_at end,
		case when not stored.found then excluded.head_ref when ` + overlayApplies + ` then excluded.head_ref else stored.head_ref end,
		case when not stored.found then excluded.merge_commit_sha when ` + overlayApplies + ` then case when excluded.has_merge_commit then excluded.merge_commit_sha else stored.merge_commit_sha end else stored.merge_commit_sha end,
		case when not stored.found then excluded.merged_at when ` + overlayApplies + ` then coalesce(excluded.merged_at, stored.merged_at) else stored.merged_at end,
		case when not stored.found then excluded.attribution_rule when ` + overlayApplies + ` then case when excluded.checked_at is null then stored.attribution_rule else excluded.attribution_rule end else stored.attribution_rule end,
		case when not stored.found then excluded.attribution_complete when ` + overlayApplies + ` then excluded.attribution_complete else stored.attribution_complete end,
		case when not stored.found then excluded.read_via when ` + overlayApplies + ` then case when excluded.has_read_via then excluded.read_via else stored.read_via end else stored.read_via end,
		stored.stored_head_sha, stored.stored_base_ref, stored.stored_state, stored.stored_issue_key,
		stored.stored_head_ref, stored.stored_merge_commit_sha, stored.stored_read_via, stored.ci_read_whole_sha
	from laid_heads stored
	cross join lateral (select
		stored.next_place as head_sha, stored.next_place as base_ref, stored.next_place as state, stored.next_place as issue_key,
		case when ` + answerHasEvent + `[stored.next_place] then ` + answerEvent + `[stored.next_place] end as event_at,
		case when ` + answerHasChecked + `[stored.next_place] then ` + answerChecked + `[stored.next_place] end as checked_at,
		stored.next_place as head_ref, stored.next_place as merge_commit_sha,
		case when ` + answerHasMergedAt + `[stored.next_place] then ` + answerMergedAt + `[stored.next_place] end as merged_at,
		` + answerRule + `[stored.next_place] as attribution_rule,
		` + answerComplete + `[stored.next_place] as attribution_complete,
		stored.next_place as read_via,
		` + answerHasMerge + `[stored.next_place] as has_merge_commit,
		` + answerHeadCode + `[stored.next_place] as head_code,
		` + answerStateCode + `[stored.next_place] as state_code,
		` + answerHasVia + `[stored.next_place] as has_read_via
	) excluded
	where stored.next_place <> 0
), pull_request_heads (repo, number, ` + headLaidColumns + `, ci_read_whole_sha) as not materialized (
	select repo, number, ` + headLaidColumns + `, ci_read_whole_sha from (
		select repo, number, ` + headLaidColumns + `, ci_read_whole_sha, false as laid from public.pull_request_heads
		union all
		select laid.repo, laid.number,
			case laid.head_sha when 0 then laid.stored_head_sha else ` + answerHead + `[laid.head_sha] end,
			case laid.base_ref when 0 then laid.stored_base_ref else ` + answerBase + `[laid.base_ref] end,
			case laid.state when 0 then laid.stored_state else ` + answerState + `[laid.state] end,
			case laid.issue_key when 0 then laid.stored_issue_key else ` + answerIssue + `[laid.issue_key] end,
			laid.event_at, laid.checked_at,
			case laid.head_ref when 0 then laid.stored_head_ref else ` + answerRef + `[laid.head_ref] end,
			case laid.merge_commit_sha when 0 then laid.stored_merge_commit_sha else ` + answerMerge + `[laid.merge_commit_sha] end,
			laid.merged_at, laid.attribution_rule, laid.attribution_complete,
			case laid.read_via when 0 then laid.stored_read_via else case when ` + answerHasVia + `[laid.read_via] then ` + answerVia + `[laid.read_via] end end,
			laid.ci_read_whole_sha, true from laid_heads laid where laid.next_place = 0
	) heads
	where heads.laid or (heads.repo, heads.number) not in (
		select laid.repo, laid.number from laid_heads laid where laid.next_place = 0
		union all select answer.repo, answer.number from answered_heads answer where {{kept}})
)`
const answeredHeads2 = answerParameters2 + answeredHeadPlaces + answeredHeadFold
const answeredHeads3 = answerParameters3 + answeredHeadPlaces + answeredHeadFold
const answeredHeads4 = answerParameters4 + answeredHeadPlaces + relevantAnsweredPulls + answeredHeadFold
