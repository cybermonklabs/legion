package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// IssueBlockerFact is the fact issue_unmet_blockers (migration 20261225132501) judges for one
// blocker: target is the alias of the blocker's issues row, delivery the alias of its delivery and
// close evidence, and dependent the SQL of the key of the issue it blocks. Beside the blocker's
// status the fact carries the disposition Dispatch recorded for its close (close), how many
// planned merges its selected plan holds (integrations), how many of those have a bound pull
// request whose protected merge Dispatch finalized (qualified), what still holds the wait (owed),
// and whether the issue it blocks delegates it, as its own child. IssueBlockerDecisionJoin
// answers all of those for the row target.
func IssueBlockerFact(target, delivery, dependent string) string {
	return `jsonb_build_object(
			'status', ` + target + `.status,
			'close', ` + delivery + `.close_disposition,
			'delegated', ` + target + `.parent_key = (` + dependent + `),
			'integrations', ` + delivery + `.integrations,
			'qualified', ` + delivery + `.qualified,
			'owed', ` + delivery + `.owed)`
}

// IssueBlockerDecisionJoin joins the delivery and close evidence of the blocker whose issues row
// is the alias target, which IssueBlockerFact reads. The database judges the delivery, in
// issue_blocker_deliveries (migrations 20261231222745 and 20270101094843). targets is the SQL text[] of the keys of every
// blocker of the read, in terms that do not name target: PostgreSQL then calls that function once for
// the read, and not once for each blocker. A blocker that targets leaves out reads as one with no
// planned merge, so its waiter waits until it is done. While
// issue_planned_blocker_delivery_enabled() answers false, the decision uses only the blocker's
// status, and the join scans no delivery table, calls no function and answers no row.
//
// A planned merge is a slot of the issue's selected plan that separately merges and is not
// cancelled: workflowstore.SyncTaskPlan stamps each slot with workflowstore.Plan.SeparatelyMerges
// of the plan it selects, so the merge obligation is the current plan's, never the task an attempt
// was taken under, and a slot the plan no longer holds is cancelled. A planned merge is delivered
// when a pull request bound to its slot merged and the newest pull_request.finalized outcome
// Dispatch recorded for that merge judges it protected, at the head, merge commit and base the
// pull request holds — the identity the dependency reader checks (workflowstore's
// protectedTaskFinalization). The newest outcome is the issue's latest of the pull request's
// repository, number and merged state, the key delivery's finalized writer compares each new
// judgment with: a later correction that judges the merge unprotected (delivery's
// finalizedCorrections, after the repository's default branch moves) takes the delivery back
// until a newer protected outcome restores it. integrations counts the planned merges, qualified
// the delivered ones.
//
// A planned merge whose task passed with no commit and no pull request, on inputs that still
// stand, changed nothing and needs no protected write (R40), as task readiness reads it
// (workflowstore's issueDelivery): it is no planned merge here, so it neither fills nor holds the
// wait, and a blocker whose planned merges all changed nothing takes a verified close. SQL sees
// the inputs stand (workflowstore's attemptPassStands and attemptInputsStand) only for a result
// that took no input and still takes none: the newest accepted or applied report decided pass at
// no commit and names no pull request, no launch of the attempt and no binding names one, no
// unmerged failure round failed the attempt, the attempt recorded no dependency inputs and no input
// attempts, the issue holds no blocked_by (each blocker's delivery is an input of every task), the
// task in the issue's newest plan names no need, attested task, qualified need, child issue or
// pull request, and the issue's blocked_by basis has not moved since the report was accepted
// (workflowstore's legacyReportBasis, which reads every result without dependency inputs). Any
// other passed merge, and one whose task has not reported, is owed.
//
// A pull request is bound to a slot by its task's binding (workflow_task_pull_requests) or by
// being the pull request the slot's selected result reports, as the task reads take it
// (workflowstore.TaskWorkflow.ReportedPull of TaskResultAttempt): the newest accepted or applied
// report of the slot's attempt, or of its released result attempt, gives its result pull request,
// else the pull request its newest launch was placed on. One bound to a slot
// that does not merge, or bound to another issue, is proved not to be this issue's planned work,
// and neither fills nor holds the wait. One attributed to the issue and bound nowhere has unresolved
// ownership (R51): merged, it fills no planned merge; open, it holds the wait.
//
// A plan task's slot whose merges is null has not been stamped since the column was added (a
// database that ran the unreleased draft of 20261224235001 holds such slots): whether it merges is
// unknown, so it holds the wait until its issue's next plan write stamps it. A plan task's slot is
// one whose task_id is the task's own id and differs from its key; the merger and retro slots
// SyncTaskPlan generates, and the plan's custody slot (workflowstore.PlanningTaskKey), carry their
// key as their task_id, are no plan task, and hold nothing whatever their stamp. owed counts the
// planned merges not delivered, the unstamped plan-task slots, and the open unbound pull requests.
//
// close_disposition is the mark Dispatch recorded of a done issue's close at its current close
// sequence, the newest issue.closed event of the issue at or before its last_seq: verified,
// ordinary or cancelled, raw, so a close that carries no mark — one from before Dispatch recorded
// one — is told from a close it recorded ordinary. The mark of an issue that is not done belongs
// to a close a reopen undid, and this answers none. issue_unmet_blockers holds what each means
// for a waiter.
//
// issue_blocker_deliveries reads the present tables, also in a read at a past time (asof.Bind), which
// has no delivery evidence. So its argument names only blockers with a slot or an open pull request:
// neither table has a row at a past time, and the function does not run for the null that is left.
func IssueBlockerDecisionJoin(target, targets string) string {
	judged := target + "_judged"
	return ` left join lateral issue_blocker_deliveries((
			select array_agg(delivery_work.issue_key) from (
			  select issue_key from workflow_task_slots
			  union all select issue_key from pull_request_heads where state = 'open'
			) delivery_work
			where delivery_work.issue_key = any(` + targets + `) and issue_planned_blocker_delivery_enabled()
		)) ` + judged + ` on ` + judged + `.blocker = ` + target + `.key
		left join lateral (
			select coalesce(` + judged + `.integrations, 0) as integrations, coalesce(` + judged + `.qualified, 0) as qualified,
			       coalesce(` + judged + `.owed, 0) as owed,
			       (select delivery_close.payload #>> '{close,disposition}'
			          from events delivery_close
			         where ` + target + `.status = 'done' and delivery_close.issue_key = ` + target + `.key
			           and delivery_close.type = 'issue.closed'
			           and delivery_close.seq <= ` + target + `.last_seq
			         order by delivery_close.seq desc limit 1) as close_disposition
			 where issue_planned_blocker_delivery_enabled()
		) ` + target + `_delivery on true`
}

// IssueUnmetBlockersOf is the SQL text[] of the unmet blockers of the issue keyed by key: the
// issue's blocked_by targets and the fact of each, passed to issue_unmet_blockers (migration
// 20261225132501), which holds the rule. It names issue_links and issues in the statement itself,
// so a read at a past time reads the shadows of both (asof.Bind).
func IssueUnmetBlockersOf(key string) string {
	return `issue_unmet_blockers((select jsonb_object_agg(unmet_link.target_key, ` +
		IssueBlockerFact("unmet_target", "unmet_target_delivery", key) + `)
		from issue_links unmet_link join issues unmet_target on unmet_target.key = unmet_link.target_key` +
		IssueBlockerDecisionJoin("unmet_target", `array(select unmet_among.target_key from issue_links unmet_among
			where unmet_among.issue_key = `+key+` and unmet_among.kind = 'blocked_by')`) + `
		where unmet_link.issue_key = ` + key + ` and unmet_link.kind = 'blocked_by'))`
}

// UnmetBlockers is what holds an issue. Where the statements that read it may run in a database role of requests, Seen has
// the keys of the unmet blockers that the reader sees, and Unseen is whether another one holds the issue too: it tells
// neither which one that is nor how many there are. Elsewhere Seen has every unmet blocker, whoever reads.
type UnmetBlockers struct {
	Seen   []string
	Unseen bool
}

// Hold reports whether a blocker holds the issue, one that the reader does not see too.
func (u UnmetBlockers) Hold() bool { return u.Unseen || len(u.Seen) > 0 }

const viewerSeesProjectOf = `.project_key in (select unnest((select public.dispatch_viewer_projects())))`

var requestUnmetBlockers = `
	select coalesce(array_agg(judged.key order by judged.place) filter (where judged.seen), '{}'), coalesce(bool_or(not judged.seen), false)
	from issues held
	left join lateral (
		select unmet.key, unmet.place, blocker` + viewerSeesProjectOf + ` as seen
		from unnest(` + IssueUnmetBlockersOf("held.key") + `) with ordinality unmet(key, place)
		join issues blocker on blocker.key = unmet.key
	) judged on true
	where held.key = $1 and held` + viewerSeesProjectOf + `
	group by held.key`

// ReadUnmetBlockers reads what holds the issue key for a reader whose statements on q may run in a database role of
// requests (MayRunAsRequest). The row policies hide the link to a hidden blocker with the blocker, so there the decision
// runs as the tables' owner, and no key that the reader does not see leaves the database. An issue that the reader does not
// see answers pgx.ErrNoRows. Where the statements of q run as the owner, it answers each unmet blocker in Seen, whoever
// asks, and the caller withholds what its reader may not see.
func ReadUnmetBlockers(ctx context.Context, q Queryer, key string) (UnmetBlockers, error) {
	var unmet UnmetBlockers
	if !MayRunAsRequest(ctx, q) {
		err := q.QueryRow(ctx, `select `+IssueUnmetBlockersOf("$1"), key).Scan(&unmet.Seen)
		return unmet, err
	}
	err := AsOwnerIn(ctx, q, OwnerReadsIssueEligibility, func(owner Queryer) error {
		return unmet.scan(owner.QueryRow(ctx, requestUnmetBlockers, key))
	})
	return unmet, err
}

// QueueUnmetBlockers queues on b, a batch that its caller sends on q, what ReadUnmetBlockers reads where the statements of q
// may run in a database role of requests. It is for no other q. An issue that the reader does not see calls no take.
func QueueUnmetBlockers(ctx context.Context, q Queryer, b *pgx.Batch, key string, take func(UnmetBlockers) error) error {
	return QueueReadAsOwner(ctx, q, b, OwnerReadsIssueEligibility, func(b *pgx.Batch) {
		b.Queue(requestUnmetBlockers, key).QueryRow(takeUnmetBlockers(take))
	})
}

// QueueUnmetBlockersAfterWrites is QueueUnmetBlockers on the write batch of a transaction of a request.
func QueueUnmetBlockersAfterWrites(b *WriteBatch, key string, take func(UnmetBlockers) error) {
	QueueAsOwner(b, OwnerReadsIssueEligibility, func(b *WriteBatch) {
		b.Queue("read what holds the issue", requestUnmetBlockers, key).QueryRow(takeUnmetBlockers(take))
	})
}

func takeUnmetBlockers(take func(UnmetBlockers) error) func(pgx.Row) error {
	return func(row pgx.Row) error {
		var unmet UnmetBlockers
		switch err := unmet.scan(row); {
		case errors.Is(err, pgx.ErrNoRows):
			return nil
		case err != nil:
			return err
		}
		return take(unmet)
	}
}

func (u *UnmetBlockers) scan(row pgx.Row) error { return row.Scan(&u.Seen, &u.Unseen) }
