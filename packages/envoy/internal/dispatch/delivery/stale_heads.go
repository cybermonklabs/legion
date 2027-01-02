package delivery

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const linkReadHeadState = `h.state in ('open', 'merged')`

const unparkLinkedRead = `
	with made_due as (
		update pull_request_link_reads l set due_at = clock_timestamp()
		where l.repo = lower($1) and l.number = $2 and l.due_at = 'infinity'
			and exists (select from pull_request_heads h
				where h.repo = $1 and h.number = $2 and ` + linkReadHeadState + `)
		returning l.repo
	)
	select pg_notify('` + MergeWindowRefreshChannel + `', '') from made_due`

// PullRequestHeadBatch is how many rows the reconcile reads in one pass.
const PullRequestHeadBatch = 200

// StalePullRequestHeads offers at most limit rows: unread open or merged rows, rows judged
// under an older rule, open rows missing current attribution inputs, and attributed open rows
// missing a base observation or holding conflicting base observations. The unread rows have
// their own selection. The other rows share the rejudge budget.
//
// A stamped row is eligible again when a writer leaves it unread, a newer rule can judge it,
// or its attribution inputs or base observation need a read. The reconcile reads a parent's
// pull request each ParentPullRequestReadEvery, since no event of it reaches Dispatch.
// GitHub's `pull_request` events carry each change GitHub makes to an open pull request — a push
// is `synchronize`, a close or a merge `closed`, a reopen `reopened`, a new base branch `edited`,
// and a rename of its head branch closes it. The intake writes the row from each
// (recordPullRequestHead). A delivery the
// listener failed is sent again by the redelivery sweep (redeliver) for as long as GitHub keeps
// it, 72 hours, and the intake's durable keeps what reached the stream while no process consumed
// it.
//
// This list is the one statement of the pass's limits; every other passage cites it. Each of these
// reaches an open pull request's row only at the pull request's next event or its merge:
//
//   - a close or a merge whose delivery was lost and that no branch push carries
//     (LeaveClosedHeadsUnread): a close that keeps its head branch, a merge whose base-branch
//     push names no number in its head commit's subject (a rebase merge, or every pull request
//     but the last of a batch one push lands), and one whose push was lost too. Each leaves the
//     row open and its issue's checks held back;
//   - a delivery GitHub stopped keeping (72 hours) and an envelope that aged out of the stream (72
//     hours) before Dispatch consumed it;
//   - an issue's move to another repository, a link to a GitHub issue the pull request's body
//     cites, and an issue created after the pull request named its key;
//   - the same three Dispatch changes on a row an event keeps without attributing it, which reads
//     nothing of Dispatch: while the row stores no commit keys at its head, an event that cannot
//     change its inputs keeps the issue its last read decided (keptHeadRead), so each of the three
//     reaches the row only at the next write that attributes it;
//   - a refresh whose read of the commit messages failed: it stamps the row, so the commit
//     messages wait for the next event;
//   - a process that stops between an issue write's commit and its link mark, and a read whose
//     attribution was made before a link committed and whose write lands after the mark;
//   - GitHub's own retarget of a pull request whose base branch was deleted after its merge or
//     renamed, which GitHub's documentation does not say sends `edited`;
//   - a read in the row's own second that says closed over an open row, as a refresh answered
//     between a close and a reopen of one second does: it stores the row closed, and no pass reads
//     a closed row, so the row stays out of its issue's checks (headReadConflict).
//
// A lost `synchronize` heals in part: a result recorded at the new head reads GitHub through,
// since no stored row heads that commit (HeadStoredAt). A read in the row's own second that
// differs from an open row it leaves open, or from a closed row, leaves it unread, and the row is
// read until a read agrees with it or closes it: twice more where the stale read moved the head,
// once where it reopened a closed row. The pass
// reads at most limit rows, in the order of their repository and number, so a burst of unread rows
// larger than that, as the migration that left every open row unread makes, is read over several
// passes.
//
// A merged row is revisited from GitHub by nothing but this pass: a merged row is written once
// more at most, by an envelope or a read-through, and a recorded result reads through only for a
// commit no head Dispatch knows. The walk of the stored rows (AttributePullRequests) judges the
// issue of a merged pull request of the delivery population again from the inputs its delivery
// row stores, where those name the head repository, and so moves its head row when a link, a
// reparent or a project's default repository changes what those inputs name; it reads nothing from
// GitHub. So a merged row whose last write did not decide its issue, and that no stored inputs
// judge, stays as that write left it: a merge delivered by a `pull_request` envelope naming no head
// repository, or carrying a body the listener cut from a pull request whose head is this
// repository's, is one such row (recordPullRequestHead attributes nothing from either), and so is
// every pull request merged under an older attribution rule. Such a row credited to nobody leaves
// every `before_merge` result at its head standing at no basis for ever, and one that kept the
// issue an earlier read credited keeps it for ever, though the pull request was edited to name
// another before it merged.
//
// The unread term takes a row whatever its issue: an incomplete write may keep the attribution
// an earlier read chose. Restricting this term to uncredited rows could leave that attribution
// in place without a later full read.
//
// A change of attribution ranking can move a credited row, so rows already credited are read
// again with the rest. This includes open rows: no timer reads an open row a read has stamped.
// The rule term excludes rows offered by the unread term, which already offers them whenever
// there is room under the limit, so a row is not read twice in one pass.
//
// Each unread write, attribution rule version, or missing base observation owes one offer. The
// read ends the offer whatever it concluded, but for a read that itself leaves the row unread
// (headReadConflict, and a refresh whose commit list GitHub failed to return now,
// readPullRequestHead). Only a reader of GitHub stamps attribution_rule and checked_at — the
// reconcile's own refresh (RefreshPullRequestHead), MarkPullRequestHeadChecked for a row it could
// not read at all, the read-through, and a complete envelope that says the state. A merge
// envelope that leaves an attributed pull without both GitHub IDs keeps it due for a refresh.
// Other refreshes stamp the current rule
// whether or not GitHub's answer attributed the row or let it read every source (but for a commit
// list GitHub failed to return now, above), and the row comes
// back only when a later write leaves it unread or a later build raises that constant, which is
// how a change to the attribution reaches the rows already stored, and how a column a merged row
// gains is filled: rule 6's refresh stores each merged row's merge commit and merge time from
// GitHub's answer (headRow, upsertHeadRow). The `checked_at is null` of the unread term keeps
// that bound: without it every row would come back every pass for ever.
// A row that keeps its issue because a GitHub repository id is unknown (AttributionRuleVersion) is
// left out until the issue's project has recorded one, since a read before that changes nothing
// and would take the place of a row it could settle. A row credited to nobody that an id could
// credit is left out until a project has recorded the id of the pull request's repository after the
// row's read, so one whose repository has another id than the project's is not read for it.
// Keep the upsertHeadEnvelopeIdentityDue reset on the event path for read/write parity because
// answeredHeadsRelation passes an empty fromEvent to headLaidRules and therefore omits event writes.
// A REST answer that carries no base SHA still records that the row was read, as does a terminal
// refusal (MarkPullRequestHeadChecked), so a missing SHA alone never keeps a row in the batch.
//
// The unread and older-rule selections have partial indexes on open rows, unread merged rows,
// and merged rows with older attribution.
// PostgreSQL still reads the whole table for the rule half where it expects that to cost less.
//
// The rule half also offers, once, an open row a complete read stamped under this build's rule that
// stores no read inputs (read_inputs_digest), as every row written before them does: its refresh
// stores the inputs and, where the commits can decide its issue, the commit keys, so an event the
// row's read stands for keeps it without a read (keptHeadRead) and the keys are filled off the
// event path. A read that got no answer stores an empty digest to end that offer. An open row with
// complete attribution and missing provider IDs is then retried once its last read is no later than
// retryBefore, behind the existing offers; one that refused GitHub's answer is not (refusedAnswerDigest).
//
// The rule half is read in a pass of its own, bounded by RejudgedHeadsPerPass, and the rest of
// limit goes to the rows a reader meets now, the rows a write left unread, whose read decides a
// live result or ends an offer. A production-shaped table was measured at 12,000 merged rows,
// against an installation's 5,000 reads an hour.
// That population is not a current API-call count: each refreshed row costs one pull-request read
// plus commit pages when no rank above commit trailers names an issue, even when title or body
// mentions already do (attributeHead), at most 100 commits per page. RejudgedHeadsPerPass bounds
// rows per pass, not calls per pass. At most one pass runs in each 4.5-minute period of the
// reconcile's lease; that row bound alone does not reserve API calls for live reads. It applies
// to the sum of the two selects, so a pass never offers more than limit rows. The rule half
// offers open rows before merged ones within that same bound: an open row's head decides a live
// result and was stamped recently by its own events, so read-time order alone would leave it
// behind the merged backlog.
// If repository proof is due, the rejudge budget makes room for one proof and one ordinary
// checked row within the same batch limit. Any room the checked offers leave goes to unread rows.
//
// A row can refuse GitHub's answer: no write ends a merge, and none lays an older copy over a row.
// For lateCopyLimit after the row's own event such an answer can be a late copy of the pull request,
// so the row stays due. After that the answer is of another pull request, one of a repository that
// has taken the name, and each later answer would be refused too. The pass then settles the row
// under the current rule, as after a 404 (settleRefusedAnswer).
//
// The rule half also offers, once after the issue's import, a merged row that an imported report
// names while the report has no stored ids of it or the row has no proof of its repository. The
// write of that read owes the issue a settle (upsertPullRequestHeadInTx). The minute after the
// import covers a read that wrote the row while the import's transaction was open.
//
// Neither select offers a row with a read_via, a pull request of a fork's parent: the parent pull
// requests step reads it, with the fork's installation token (readPullRequestHead mints
// read_via's, whoever reads the row) and under its own caller kind (Reconcile.ReadParentPullRequests):
// an open one once its last read is ParentPullRequestReadEvery old, and a merged one if no read
// has stamped it. A merged one whose last read is that old is read too while it stands at an older
// attribution rule and does not wait for a repository id. An offer here would read the row a second
// time, counted under delivery_reconcile.
func StalePullRequestHeads(ctx context.Context, pool *store.Pool, limit int, now, retryBefore time.Time) ([]PullRequestHead, error) {
	return listStaleHeads(ctx, pool, stalePullRequestOffersQuery, AttributionRuleVersion, limit, now, RejudgedHeadsPerPass, retryBefore)
}

const refusedOpenPullWithoutIdentity = `(state = 'open' and issue_key is not null and attribution_complete
	and attribution_rule = $1 and event_at is not null and facts_at is not null
	and read_inputs_digest = '' and base_sha_head is not null and not base_sha_unordered
	and (coalesce(pull_repository_id, 0) <= 0 or coalesce(pull_request_id, 0) <= 0))`

const importedPullsToRead = `
	from workflow_task_imports i
	join issues on issues.key = i.issue_key and issues.closed_at is null
	join workflow_run_reports r on r.issue_key = i.issue_key and r.state in ('accepted', 'applied')
	join workflow_run_launches l on l.issue_key = r.issue_key and l.run_id = r.run_id and l.launch = r.launch
	join pull_request_heads h on h.issue_key = i.issue_key
		and h.number::text in (r.result_pull_request->>'number', l.placement->>'pull_request')` + store.PullRequestRepositoryProofJoins + `
	where h.state = 'merged' and h.read_via is null
	  and coalesce(h.checked_at, '-infinity') <= i.imported_at + interval '1 minute'
	  and (coalesce(r.pull_request_id, 0) = 0 or (` + store.PullRequestRepositoryProof + `) is null)
	  and exists (
		select from project_repository_ids p
		where p.project = issues.project_key and p.recorded_at <= i.imported_at
		  and p.repository_id = coalesce(nullif(h.pull_repository_id, 0), p.repository_id))`

const oweImportedPullRead = `
	select check_states_owe(due.issue_key) from (
		select distinct h.issue_key` + importedPullsToRead + ` and h.repo = $1 and h.number = $2) due`

var stalePullRequestOffersQuery = `with recursive ` + issuesAwaitingRepositoryID + `,
	unread as materialized (
		select repo, number from pull_request_heads
		where read_via is null
		  and ((state = 'open' and checked_at is null)
		    or (state = 'merged' and checked_at is null))
		order by repo, number
		limit $2
	), proof_due as (
		select h.repo, h.number, false as task_base_due, true as merged,
		       coalesce(h.task_repository_refresh_after, h.checked_at) as due_at,
		       false as retry_identity,
		       h.pull_repository_id as proof_repository_id, h.pull_request_id as proof_pull_id
		` + legacyTaskPullsNeedingRepositoryProof + ` and h.attribution_rule >= $1
		  and not (h.state = 'open' and ((h.attribution_rule = $1 and h.read_inputs_digest is null)
		        or (h.base_sha_head is null or h.base_sha_unordered)))
		  and (h.task_repository_refresh_after is null or h.task_repository_refresh_after <= $3)
	), reserved as (
		select * from proof_due order by due_at, repo, number
		limit (least($2::bigint, $4::bigint) > 1)::int
	), budget as (
		select least($2::bigint, $4::bigint, greatest(
			$2::bigint - (select count(*) from unread),
			2 * (select count(*) from reserved))) as capacity
	), ordinary_due as not materialized (
		select repo, number, false as task_base_due, state <> 'open' as merged, checked_at as due_at,
		       (` + refusedOpenPullWithoutIdentity + `) is true as retry_identity,
		       0::bigint as proof_repository_id, 0::bigint as proof_pull_id
		from pull_request_heads where read_via is null and checked_at is not null
		  and ((state in ('open', 'merged') and attribution_rule < $1 and not ` + headAwaitsRepositoryID + `)
		    or (state = 'open' and attribution_complete and
		        ((attribution_rule = $1 and read_inputs_digest is null)
		         or (issue_key is not null and (base_sha_head is null or base_sha_unordered))))
		    or (` + refusedOpenPullWithoutIdentity + ` and checked_at <= $5))
		union all
		select repo, number, true, true, coalesce(task_base_refresh_after, checked_at), false, 0::bigint, 0::bigint
		from pull_request_heads where read_via is null and attribution_rule >= $1
		  and (task_base_refresh_after is null or task_base_refresh_after <= $3)
		  and ` + taskPullBaseOwed + `
		union all
		select distinct h.repo, h.number, false, true, h.checked_at, false, 0::bigint, 0::bigint` + importedPullsToRead + `
		  and h.checked_at is not null and h.attribution_rule >= $1
		  and not (h.base_ref = '' and h.attribution_source = 'task_binding' and h.pull_repository_id > 0 and h.pull_request_id > 0)
		  and not exists (select from proof_due where proof_due.repo = h.repo and proof_due.number = h.number)
	), checked_companion as (
		select repo, number from ordinary_due
		order by retry_identity, task_base_due, merged, due_at, repo, number
		limit (select count(*) from reserved)
	), due as (
		select * from ordinary_due
		union all
		select proof.* from proof_due proof
		where not exists (select from reserved where repo = proof.repo and number = proof.number)
	), rejudged as (
		(select * from due
		 order by ((repo, number) in (select repo, number from checked_companion)) desc,
		          retry_identity, proof_repository_id > 0, task_base_due, merged, due_at, repo, number
		 limit (select capacity - (select count(*) from reserved) from budget))
		union all
		select * from reserved
	), offers as (
		(select repo, number, false as rejudged, false as task_base_due, false as merged,
		        null::timestamptz as due_at, false as retry_identity, 0::bigint as proof_repository_id, 0::bigint as proof_pull_id
		 from unread order by repo, number limit ($2 - (select count(*) from rejudged)))
		union all
		select repo, number, true, task_base_due, merged, due_at, retry_identity, proof_repository_id, proof_pull_id
		from rejudged
	)
	select repo, number, task_base_due, proof_repository_id, proof_pull_id from offers
	order by rejudged, retry_identity, proof_repository_id > 0, task_base_due, merged, due_at, repo, number`

// RejudgedHeadsPerPass bounds reads for older attribution, missing inputs, missing or ambiguous bases, missing repository proof,
// and the pull requests of imported reports.
// The rest of the batch is available for unread rows.
const RejudgedHeadsPerPass = 50

func listStaleHeads(ctx context.Context, pool *store.Pool, query string, args ...any) ([]PullRequestHead, error) {
	rows, err := pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list the stale pull request heads: %w", err)
	}
	defer rows.Close()
	var heads []PullRequestHead
	for rows.Next() {
		var head PullRequestHead
		if err := rows.Scan(&head.Repo, &head.Number, &head.taskBaseDue, &head.PullRepositoryID, &head.PullRequestID); err != nil {
			return nil, fmt.Errorf("list the stale pull request heads: %w", err)
		}
		heads = append(heads, head)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list the stale pull request heads: %w", err)
	}
	return heads, nil
}

var pullRequestLink = regexp.MustCompile(pullRequestURLPattern)

// LeaveLinkedHeadsUnread leaves unread the open or merged head row of each pull request whose own
// URL is one of urls, the links an issue write added or removed (issuekit's Server.WriteIssue). A link is the
// first source of a pull request's attribution
// (attributionCandidates), and no GitHub event reports one, while no pass reads a row a read has
// stamped (StalePullRequestHeads): without this a link would reach the row only at the pull
// request's next event. The delivery reconcile's next pass reads each such row once and judges it
// with the links as they now stand; until then the row keeps the issue its last read gave it. The
// merge window's read of such a pull request is owed by the write itself, in its transaction
// (QueueLinkedReads), not by this.
//
// A URL is matched as the attribution matches it, without case. A URL that is no pull request's
// own URL names no row. A closed row is left as it is, since no pass reads one. A row already unread
// is marked too: a read that began before the link must not end it (UpsertPullRequestHead).
//
// The caller writes this after the issue write commits, not inside its transaction. That
// transaction holds the issue's owner lock, and a head write that moves an attribution locks the
// row first and the owners after it (UpsertPullRequestHead), so a row locked under the owner lock
// could make each wait for the other. A process that stops between the commit and this write
// loses the mark, and the link then reaches the row at the pull request's next event, as the
// attribution inputs no write reaches do; the window's read, owed in the transaction, is not lost.
// The mark commits in a transaction of the shared pool of its own, which takes no request-write
// step and no commit mark a keyed request's context carries (store.AsideFromRequest): it is the
// reconcile's bookkeeping of a write that has committed and marked its request's Idempotency-Key,
// and no part of that write. It does take the Legion fence's step (store.WithFenceStep), so a
// raise of the fence between a daemon's write and this one can lose the mark too.
//
// It takes the lock of each head write first (store.PullRequestHeadLockOf), each pull request in a
// transaction of its own so that it never holds two. A head write judges the links and stamps the
// row in one transaction, which hides a row it inserts and shows an unread one as unread: a mark
// that did not wait for it would pass over either, and the row would stand read without the link.
func (a *Attributor) LeaveLinkedHeadsUnread(ctx context.Context, pool *store.Pool, urls []string) error {
	repos, numbers := linkedPulls(urls)
	var failed error
	for i, repo := range repos {
		if err := leaveLinkedHeadUnread(ctx, pool, repo, int(numbers[i])); err != nil {
			failed = errors.Join(failed, fmt.Errorf("leave the head of the linked pull request %s#%d unread: %w", repo, numbers[i], err))
		}
	}
	return failed
}

func leaveLinkedHeadUnread(ctx context.Context, pool *store.Pool, repo string, number int) error {
	tx, err := pool.BeginInTurn(store.AsideFromRequest(ctx), func(ctx context.Context, tx pgx.Tx) error {
		if err := duty.CheckFence(ctx, tx); err != nil {
			return err
		}
		return lockHeadLinkReadOf(ctx, tx, repo, number)
	})
	if err != nil {
		return err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if _, err := tx.Exec(ctx, leaveHeadUnread, repo, number); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func linkedPulls(urls []string) (repos []string, numbers []int64) {
	repos = make([]string, 0, len(urls))
	numbers = make([]int64, 0, len(urls))
	for _, url := range urls {
		part := pullRequestLink.FindStringSubmatch(strings.ToLower(url))
		if part == nil || part[2] == "." || part[2] == ".." {
			continue
		}
		number, _ := strconv.ParseInt(part[3], 10, 64)
		repos = append(repos, part[1]+"/"+part[2])
		numbers = append(numbers, number)
	}
	return repos, numbers
}

const leaveHeadUnread = `
		update pull_request_heads h set checked_at = null, unread_marks = nextval('pull_request_unread_marks')
		where lower(h.repo) = lower($1) and h.number = $2 and h.state in ('open', 'merged')
	`

// QueueLinkedReads queues on b, the batch of an issue write's transaction (issuekit's Server.WriteIssue), the
// merge window's reads that the change of the links urls owes (linkedReadsOwed).
// A configured repository owes the read even before the first head is visible.
// The read is owed with the links in one commit, so neither a late head nor a
// process that dies after the commit loses the read.
// The caller queues it last in its batch: the statement reads heads without
// locking them and locks only the owed rows it writes.
// With no window it queues nothing.
func (a *Attributor) QueueLinkedReads(b *store.WriteBatch, urls []string) {
	if len(a.mergeWindow) == 0 {
		return
	}
	repos, numbers := linkedPulls(urls)
	if len(repos) == 0 {
		return
	}
	b.Queue("owe the merge window the reads of the linked pull requests", linkedReadsOwed,
		repos, numbers, a.mergeWindow, MergeWindowRefreshChannel, mergewindow.MergeWindowChannel)
}

const linkedReadsOwed = `
	with owed as (
		select distinct lower(linked.repo) as repo, linked.number
		from unnest($1::text[], $2::bigint[]) as linked(repo, number)
		left join lateral (
			select h.state from pull_request_heads h
			where lower(h.repo) = lower(linked.repo) and h.number = linked.number
				and ` + linkReadHeadState + `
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
	select pg_notify($4, ''), pg_notify($5, '') where exists (select from written)`

const incompleteWindowAttribution = `
	with owed as (
		insert into pull_request_link_reads (repo, number, generation, due_at)
		values (lower($1), $2, nextval('pull_request_link_read_generations'), clock_timestamp() + $3::interval)
		on conflict (repo, number) do update set generation = excluded.generation
		returning repo
	)
	select pg_notify($4, '') from owed`

func (a *Attributor) oweWindowReads(ctx context.Context, tx pgx.Tx, repo string, number int) error {
	if len(a.mergeWindow) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, linkedReadsOwed, []string{repo}, []int64{int64(number)}, a.mergeWindow, MergeWindowRefreshChannel, mergewindow.MergeWindowChannel)
	return err
}

var mergedPullRequestSubject = regexp.MustCompile(`^Merge pull request #([1-9][0-9]{0,8}) from |\(#([1-9][0-9]{0,8})\)$`)

func pushMergedNumber(subject string) int64 {
	match := mergedPullRequestSubject.FindStringSubmatch(strings.TrimSpace(subject))
	if match == nil {
		return 0
	}
	number, _ := strconv.ParseInt(match[1]+match[2], 10, 64)
	return number
}

// LeaveClosedHeadsUnread leaves unread each open head row of repository whose close or merge a
// branch push says may have happened without its `pull_request` event reaching Dispatch, and
// answers how many rows it left unread:
//
//   - a push to branch whose head commit's subject is a merge GitHub wrote, naming a pull request
//     (pushMergedNumber), where that pull request's row is open with branch as its base;
//   - a push that deleted branch (after is GitHub's zero commit, commitid.Zero), where an open row has branch as
//     its head: a pull request's head branch is deleted once it has merged or closed.
//
// The `closed` event of such a pull request reaches the intake beside the push, in either order,
// and stamps the row with its state; so a row this leaves unread is read by the reconcile's next
// pass only where that event never came (StalePullRequestHeads), and a push whose pull request
// closed normally costs no GitHub call at all. A row that names the deleted branch but stays open
// -- a fork's branch of the same name, a branch pushed again -- costs one read of it, which stamps
// it open again.
//
// The repository is matched as every row is keyed, without case. A closed or merged row is left as
// it is. A row already unread is marked and counted too: a read that began before the push must not
// end it (UpsertPullRequestHead).
func (a *Attributor) LeaveClosedHeadsUnread(ctx context.Context, db dbWriter, repository, branch, after, subject string) (int64, error) {
	merged := pushMergedNumber(subject)
	deleted := commitid.Zero(after)
	if merged == 0 && !deleted {
		return 0, nil
	}
	tag, err := db.Exec(ctx, `
		update pull_request_heads set checked_at = null, unread_marks = nextval('pull_request_unread_marks')
		where lower(repo) = lower($1) and state = 'open'
		  and ((number = $2 and base_ref = $3) or ($4 and head_ref = $3))
	`, repository, merged, branch, deleted)
	if err != nil {
		return 0, fmt.Errorf("leave the open heads a push to %s of %s names unread: %w", branch, repository, err)
	}
	return tag.RowsAffected(), nil
}
