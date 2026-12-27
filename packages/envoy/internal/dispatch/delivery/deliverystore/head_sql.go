package deliverystore

import "github.com/sjawhar/envoy/internal/dispatch/store"

// keptHeadReadStatement answers the issue, source, completeness and read time of the row of $1#$2 where
// that row's read stands for an event at head $3 and base $4 whose own inputs it cannot change, so
// the event keeps it and reads no commit list: the row is at that head and base, read under this
// build's rule ($5) by a complete read, and either that read stored the event's digest ($6), equal
// inputs that decide the same issue, or it stores no digest, as a row written before digests does,
// its read credited the commits (commit_message), which proves the commits decided it, and the
// event names no candidate of its own ($7 false), so a full read is decided by those same commits
// alone. A row whose source is anything else proves nothing of its commits: an unresolved body
// trailer stores `none` with no commit read. An incomplete read stores no digest and keeps no
// event, so a row whose commit list GitHub refused is read again by its next event. In the write's
// transaction it locks the row, so a link change that leaves the row unread
// (LeaveLinkedHeadsUnread) lands after the write, not under it.
var keptHeadReadStatement = store.NewStatement("delivery.keptHeadRead", `
	select issue_key, attribution_source, attribution_complete, checked_at from pull_request_heads
	where lower(repo) = lower($1) and number = $2 and head_sha = $3 and base_ref = $4
		and checked_at is not null and attribution_rule = $5 and attribution_complete
		and (read_inputs_digest = $6
			or (read_inputs_digest is null and attribution_source = 'commit_message' and not $7::boolean))
	order by repo limit 1 for no key update`, store.Lock)

var storedCommitKeysStatement = store.NewStatement("delivery.storedCommitKeys", `
	select commit_keys, commit_trailer_keys from pull_request_heads
	where lower(repo) = lower($1) and number = $2 and commit_keys_head = $3 and commit_keys_base = $4 and commit_keys_version = $5
	order by repo limit 1`, store.Read)

var storeCommitKeysStatement = store.NewStatement("delivery.storeCommitKeys", `
	update pull_request_heads set commit_keys_head = $3, commit_keys_base = $4, commit_keys = $5, commit_trailer_keys = $6,
		commit_keys_version = $7
	where repo = $1 and number = $2 and head_sha = $3 and base_ref = $4`, store.Write)

var storeReadInputsStatement = store.NewStatement("delivery.storeReadInputs",
	`update pull_request_heads set read_inputs_digest = $3 where repo = $1 and number = $2`, store.Write)

const storeWindowClaimSQL = `
	with written as (
		insert into merge_bot_pull_request_claims as claim (repo, number, head_sha, updated_at, body_issue_key, head_in_repo)
		select h.repo, h.number, h.head_sha, h.event_at, $3, $4
		from pull_request_heads h where h.repo = $1 and h.number = $2 and h.state = 'open'
			and h.head_sha = $5 and h.event_at is not distinct from $6::timestamptz
		on conflict (repo, number) do update set
			(head_sha, updated_at, body_issue_key, head_in_repo) =
			(excluded.head_sha, excluded.updated_at, excluded.body_issue_key, excluded.head_in_repo)
		where (claim.head_sha, claim.updated_at, claim.body_issue_key, claim.head_in_repo) is distinct from
			(excluded.head_sha, excluded.updated_at, excluded.body_issue_key, excluded.head_in_repo)
		returning 1
	)
	select pg_notify($7, '') from written`

var storeWindowClaimStatement = store.NewStatement("delivery.storeWindowClaim", storeWindowClaimSQL, store.Write)

var endHeadLifetimeStatement = store.NewStatement("delivery.endHeadLifetime", `
	with bounds as (
		update pull_request_heads h set
			closed_at = case when $3::text <> 'open'
				then greatest(coalesce(h.closed_at, '-infinity'::timestamptz), coalesce($5::timestamptz, now()))
				else h.closed_at end,
			opened_at = case when $4::boolean
				then greatest(coalesce(h.opened_at, '-infinity'::timestamptz), coalesce($5::timestamptz, now()))
				else h.opened_at end,
			reopen_event_at = case when $4::boolean
				then greatest(h.reopen_event_at, $5::timestamptz)
				else h.reopen_event_at end
		where h.repo = $1 and h.number = $2
			and (h.state <> 'merged' or $3::text = 'merged')
		returning greatest(h.closed_at, h.opened_at) as cutoff
	)
	delete from pull_request_former_heads f using bounds
	where lower(f.repo) = any(check_states_repo_spellings($1)) and f.number = $2
		and $3::text <> 'merged'
		and bounds.cutoff is not null and (f.event_at is null or f.event_at <= bounds.cutoff)`, store.Write)

var recordFormerHeadStatement = store.NewStatement("delivery.recordFormerHead", `
	insert into pull_request_former_heads (repo, number, head_sha, event_at)
	select h.repo, h.number, $3, $4::timestamptz from pull_request_heads h
	where h.repo = $1 and h.number = $2 and h.state = 'open'
		and (greatest(h.closed_at, h.opened_at) is null or $4::timestamptz > greatest(h.closed_at, h.opened_at))
	on conflict (repo, number, head_sha) do update
		set event_at = greatest(pull_request_former_heads.event_at, excluded.event_at)`, store.Write)

var followHeadIssueStatement = store.NewStatement("delivery.followHeadIssue", `
	update delivery_pull_requests pr
	set issue_key = $3::text, attribution_inputs_stale = true, attribution_gone_since = null, attribution_retry_after = null,
		updated_at = greatest(clock_timestamp(), pr.updated_at + interval '1 microsecond')
	from (
		select stored.repo, stored.number, h.repo as head_repo
		from delivery_pull_requests stored
		left join lateral (
			select h.repo from pull_request_heads h
			where lower(h.repo) = lower(stored.repo) and h.number = stored.number
			order by h.repo = stored.repo desc, h.repo collate "C" limit 1
		) h on true
		where lower(stored.repo) = lower($1) and stored.number = $2
	) followed
	where pr.repo = followed.repo and pr.number = followed.number and followed.head_repo = $1
		and pr.issue_key is distinct from $3::text`, store.Write)

const upsertHeadNoNewer = `($17::boolean and not coalesce(excluded.event_at > stored.event_at, false))`
const upsertHeadUnordered = `(` + upsertHeadNoNewer + ` and excluded.state <> stored.state and excluded.state <> 'merged')`
const upsertHeadMoved = `(` + upsertHeadNoNewer + ` and excluded.head_sha <> stored.head_sha)`
const upsertHeadReadConflict = `(not $17::boolean and excluded.event_at = stored.event_at and not excluded.state = 'merged' and (excluded.head_sha <> stored.head_sha or excluded.state <> stored.state))`
const upsertHeadReplaced = `($17::boolean and not coalesce(excluded.event_at > stored.event_at, false) and coalesce(excluded.head_sha = stored.head_before_sha, false))`
const upsertHeadGuard = headWriteApplies + ` and not (stored.state = 'merged' and not excluded.state = 'merged')`
const upsertHeadPush = `($17::boolean and excluded.head_before_sha is not null)`
const upsertHeadValues = `
	case when ` + upsertHeadReplaced + ` then stored.head_sha else excluded.head_sha end,
	case when ` + upsertHeadReplaced + ` then stored.base_ref else excluded.base_ref end,
	case when ` + upsertHeadUnordered + ` then 'open' else excluded.state end,
	case when $13::boolean then excluded.issue_key else stored.issue_key end,
	coalesce(excluded.event_at, stored.event_at),
	case when ` + upsertHeadUnordered + ` or ` + upsertHeadMoved + ` or ` + upsertHeadReadConflict + ` then null when ` + upsertHeadNoNewer + ` then stored.checked_at else excluded.checked_at end,
	case when ` + upsertHeadReplaced + ` then stored.head_ref else excluded.head_ref end,
	case when excluded.merge_commit_sha <> '' then excluded.merge_commit_sha else stored.merge_commit_sha end,
	coalesce(excluded.merged_at, stored.merged_at),
	case when ` + upsertHeadNoNewer + ` or excluded.checked_at is null then stored.attribution_rule else excluded.attribution_rule end,
	$13::boolean,
	case when $17::boolean then null when excluded.read_via is not null then excluded.read_via else stored.read_via end`
const upsertHeadFacts = `case when ` + upsertHeadUnordered + ` or ` + upsertHeadMoved + ` or ` + upsertHeadReadConflict + ` then stored.facts_at when ` + upsertHeadNoNewer + ` then stored.facts_at else excluded.checked_at end`

var upsertHeadStatement = store.NewStatement("delivery.upsertHead", `
	with written as (insert into pull_request_heads as stored (
		repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source,
		title, url, event_at, checked_at, attribution_rule, merge_commit_sha, merged_at, head_before_sha,
		attribution_complete, read_via, facts_at
	)
	values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $14, $15, $16, nullif($18::text, ''), $13, nullif($19::text, ''), $12)
	on conflict (repo, number) do update set
		(`+headLaidColumns+`) = (`+upsertHeadValues+`),
		facts_at = `+upsertHeadFacts+`,
		ci_head_version = case when `+upsertHeadPush+`
			then coalesce(stored.ci_head_version, 0) + 1 else stored.ci_head_version end,
		ci_read_sha = case when `+upsertHeadPush+` then null else stored.ci_read_sha end,
		ci_read_version = case when `+upsertHeadPush+` then null else stored.ci_read_version end,
		attribution_source = case when $13::boolean
			then excluded.attribution_source else stored.attribution_source end,
		title = excluded.title,
		url = excluded.url,
		head_before_sha = case when `+upsertHeadReplaced+` then stored.head_before_sha
			when excluded.head_before_sha is not null or excluded.head_sha <> stored.head_sha then excluded.head_before_sha
			else stored.head_before_sha end
	where `+upsertHeadGuard+`
	returning 1)
	select exists (select from written)`, store.Write)

var insertHeadForAttributionStatement = store.NewStatement("delivery.insertHeadForAttribution", `
	insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state,
		event_at, checked_at, facts_at, attribution_rule, issue_key, attribution_source)
	values ($1, $2, $3, $4, $5, $6, $7, $8, $8, $9, $10, $11) on conflict (repo, number) do nothing`, store.Write)

const linkReadHeadState = `h.state in ('open', 'merged')`

// UnparkLinkedReadStatement makes an existing infinite-delay read due with its attribution write.
var UnparkLinkedReadStatement = store.NewStatement("delivery.unparkLinkedRead", `
	with made_due as (
		update pull_request_link_reads l set due_at = clock_timestamp()
		where l.repo = lower($1) and l.number = $2 and l.due_at = 'infinity'
			and exists (select from pull_request_heads h
				where h.repo = $1 and h.number = $2 and `+linkReadHeadState+`)
		returning l.repo
	)
	select pg_notify($3, repo) from made_due`, store.Write)

// HeadsAttributedQuery projects the effective heads used for an issue's checks.
const HeadsAttributedQuery = `
	select repo, number, head_sha, head_ref, base_ref, merge_commit_sha, is_open, checked_at, event_at, linked_repo, pull_repo, merged_at, attribution_rule,
		row_number() over (partition by is_open order by ` + NewestMergeFirst + `, pull_repo) as merge_rank,
		pull_request_head_in_repo(coalesce(nullif(pull_repo, ''), repo), number) as in_repo, coalesce(ci_read_whole_sha, '') as ci_read_whole_sha from (
		select distinct on (lower(repo), number, head_sha, checked_at, event_at, pull_repo)
			repo, number, head_sha, head_ref, base_ref, merge_commit_sha, is_open, checked_at, event_at, linked_repo, pull_repo, merged_at, attribution_rule, ci_read_whole_sha
		from (
			select coalesce(h.read_via, h.repo) as repo, h.number, h.head_sha, h.head_ref, h.base_ref, h.merge_commit_sha, h.state = 'open' as is_open,
				h.checked_at, h.event_at, '' as linked_repo,
				case when h.read_via is null then '' else h.repo end as pull_repo, h.merged_at, h.attribution_rule, h.ci_read_whole_sha
			from pull_request_heads h
			where h.issue_key = $1 and h.state in ('open', 'merged') and ` + HeadWinsItsSpellings + `
			union all
			select h.repo, h.number, h.head_sha, h.head_ref, h.base_ref, h.merge_commit_sha, h.state = 'open', h.checked_at, h.event_at, l.repo, '',
				h.merged_at, h.attribution_rule, h.ci_read_whole_sha
			from linked_pulls l
			` + linkedHeadJoin + `
			where h.state in ('open', 'merged') and ` + HeadWinsItsSpellings + `
				and h.read_via is null
		) arms
		order by lower(repo), number, head_sha, checked_at, event_at, pull_repo, linked_repo desc
	) heads
	order by greatest(checked_at, event_at) desc nulls last, number desc, repo, pull_repo`

// HeadWinsItsSpellings is true of the row h that wins among the rows of its pull request under
// every case spelling of its repository: the one whose repository sorts first, the order the CI
// reconcile and check_states_owe_pull_request read one pull request's rows in, so every reader of
// a pull request stored under two spellings reads the same row. It reads pull_request_heads as h
// and its other rows as other.
const HeadWinsItsSpellings = `not exists (
				select 1 from pull_request_heads other
				where lower(other.repo) = lower(h.repo) and other.number = h.number and other.repo < h.repo)`

var headsAttributedWriterStatement = store.NewStatement("delivery.headsAttributedStored", "with recursive "+linkedPullRequestTerms+",\n\t"+storedHeadsRelation+"\n"+HeadsAttributedQuery, store.Read)
var headsAttributedAnsweredStatement = store.NewStatement("delivery.headsAttributedAnswered", "with recursive "+linkedPullRequestTerms+",\n\t"+answeredHeads2+"\n"+HeadsAttributedQuery, store.Read).Compose(allHeadAnswers)
var headsAttributedAfterStatement = store.NewStatement("delivery.headsAttributedAfter", "with recursive "+proposedLinkedPullsTerm+",\n\t"+storedHeadsRelation+"\n"+HeadsAttributedQuery, store.Read)

// SharedPullRequestHeadRepoQuery reads the full attributed head holding both commits in one snapshot.
const SharedPullRequestHeadRepoQuery = "with attributed as (with recursive " + linkedPullRequestTerms + ",\n\t" + storedHeadsRelation + "\n" + HeadsAttributedQuery + `)
	select h.* from attributed h
	where (h.head_sha = $2 or exists (
		select from pull_request_former_heads f
		where lower(f.repo) = lower(coalesce(nullif(h.pull_repo, ''), h.repo))
		  and f.number = h.number and f.head_sha = $2
	)) and (h.head_sha = $3 or exists (
		select from pull_request_former_heads f
		where lower(f.repo) = lower(coalesce(nullif(h.pull_repo, ''), h.repo))
		  and f.number = h.number and f.head_sha = $3
	))
	order by repo, number
	limit 1`

var sharedAttributedHeadStatement = store.NewStatement("delivery.sharedAttributedHead", SharedPullRequestHeadRepoQuery, store.Read)

// NewestPullRequestHeadQuery selects the newest open or merged attributed head.
const NewestPullRequestHeadQuery = `
	select coalesce(read_via, repo), number, head_sha from pull_request_heads
	where issue_key = $1 and state in ('open', 'merged')
	order by state = 'open' desc, ` + NewestMergeFirst + `
	limit 1`

var newestHeadWriterStatement = store.NewStatement("delivery.newestHeadStored", storedHeadsWith+NewestPullRequestHeadQuery, store.Read)
var newestHeadAnsweredStatement = store.NewStatement("delivery.newestHeadAnswered", "with recursive "+answeredHeads2+"\n"+NewestPullRequestHeadQuery, store.Read).Compose(allHeadAnswers)

// HeadStoredAtQuery tests whether a commit has an effective stored head.
const HeadStoredAtQuery = `
	select count(*) > 0,
		coalesce(bool_or(not attribution_complete and issue_key is distinct from $3::text), false)
	from pull_request_heads
	where lower(repo) = lower($1) and head_sha = $2 and state in ('open', 'merged')`

var headStoredAtWriterStatement = store.NewStatement("delivery.headStoredAtStored", storedHeadsWith+HeadStoredAtQuery, store.Read)
var headStoredAtAnsweredStatement = store.NewStatement("delivery.headStoredAtAnswered", "with recursive "+answeredHeads4+"\n"+HeadStoredAtQuery, store.Read).Compose(relevantHeadAnswers)

const stampPullRequestHeadCheckedSQL = `
	update pull_request_heads set checked_at = $3, attribution_rule = $4, read_inputs_digest = ''
	where repo = $1 and number = $2`

var stampHeadCheckedStatement = store.NewStatement("delivery.stampHeadChecked", stampPullRequestHeadCheckedSQL, store.Write)
var stampRefusedWindowHeadStatement = store.NewStatement("delivery.stampRefusedWindowHead", `
	with stamped as (`+stampPullRequestHeadCheckedSQL+` returning number, state, issue_key
	), owed as (
		insert into pull_request_link_reads (repo, number, generation, due_at)
		select lower($1), number, nextval('pull_request_link_read_generations'), clock_timestamp() + $5::interval
		from stamped where state = 'open' and issue_key is null
		on conflict (repo, number) do update set generation = excluded.generation
		returning repo
	)
	select pg_notify($6, '') from owed`, store.Write)
var leaveHeadsUnreadStatement = store.NewStatement("delivery.leaveHeadsUnread", `
	update pull_request_heads h set checked_at = null
	from unnest($1::text[], $2::bigint[]) as linked(repo, number)
	where lower(h.repo) = lower(linked.repo) and h.number = linked.number
		and h.state in ('open', 'merged') and h.checked_at is not null`, store.Write)
var linkedReadsOwedStatement = store.NewStatement("delivery.linkedReadsOwed", `
	with owed as (
		select distinct lower(linked.repo) as repo, linked.number
		from unnest($1::text[], $2::bigint[]) as linked(repo, number)
		left join lateral (
			select h.state from pull_request_heads h
			where lower(h.repo) = lower(linked.repo) and h.number = linked.number
				and `+linkReadHeadState+`
			order by (h.state = 'open') desc limit 1
		) h on true
		where lower(linked.repo) in (select lower(w) from unnest($3::text[]) w)
			and (h.state is null or h.state = 'open')
	), written as (
		insert into pull_request_link_reads (repo, number, generation, due_at)
		select repo, number, nextval('pull_request_link_read_generations'), clock_timestamp()
		from owed order by repo, number
		on conflict (repo, number) do update set generation = excluded.generation, due_at = excluded.due_at
		returning repo
	)
	select pg_notify($4, notified.repo), pg_notify($5, '') from (select distinct repo from written) notified`, store.Write)
var incompleteWindowAttributionStatement = store.NewStatement("delivery.incompleteWindowAttribution", `
	with owed as (
		insert into pull_request_link_reads (repo, number, generation, due_at)
		values (lower($1), $2, nextval('pull_request_link_read_generations'), clock_timestamp() + $3::interval)
		on conflict (repo, number) do update set generation = excluded.generation
		returning repo
	)
	select pg_notify($4, '') from owed`, store.Write)
