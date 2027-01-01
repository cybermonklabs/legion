package store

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
// issue_blocker_deliveries (migration 20261231222745). targets is the SQL text[] of the keys of every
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
	return issueBlockerDeliveryJoin(target, targets, "issue_planned_blocker_delivery_enabled()")
}

func issueBlockerDeliveryJoin(target, targets, enabled string) string {
	judged := target + "_judged"
	return ` left join lateral issue_blocker_deliveries((
			select array_agg(delivery_work.issue_key) from (
			  select issue_key from workflow_task_slots
			  union all select issue_key from pull_request_heads where state = 'open'
			) delivery_work
			where delivery_work.issue_key = any(` + targets + `) and (` + enabled + `)
		)) ` + judged + ` on ` + judged + `.blocker = ` + target + `.key
		left join lateral (
			select coalesce(` + judged + `.integrations, 0) as integrations, coalesce(` + judged + `.qualified, 0) as qualified,
			       coalesce(` + judged + `.owed, 0) as owed,
			       ` + issueBlockerCloseDisposition(target) + ` as close_disposition
			 where (` + enabled + `)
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

func issueBlockerCloseDisposition(target string) string {
	return `(select delivery_close.payload #>> '{close,disposition}'
	          from events delivery_close
	         where ` + target + `.status = 'done' and delivery_close.issue_key = ` + target + `.key
	           and delivery_close.type = 'issue.closed'
	           and delivery_close.seq <= ` + target + `.last_seq
	         order by delivery_close.seq desc limit 1)`
}

// TaskAdmissionBlockersQuery reads the compatibility decision and its display evidence in one
// statement. Before cutover, a native workflow also judges delivery for a blocker whose recorded
// close was ordinary or cancelled. It keeps the status fence on open blockers. After cutover,
// issue_unmet_blockers applies the planned-delivery rule to all blockers.
func TaskAdmissionBlockersQuery(key string) string {
	const target = "unmet_target"
	targets := `array(select closed_target.key
		from issue_links closed_link join issues closed_target on closed_target.key = closed_link.target_key
		where closed_link.issue_key = (` + key + `) and closed_link.kind = 'blocked_by'
		  and (issue_planned_blocker_delivery_enabled() or
		       ` + issueBlockerCloseDisposition("closed_target") + ` in ('ordinary', 'cancelled')))`
	return `select issue_unmet_blockers('{}'::jsonb), closed,
		case when issue_planned_blocker_delivery_enabled() then '{}'::text[]
		     else issue_unmet_planned_blockers(closed_facts) end
		from (
			select jsonb_object_agg(key, fact) as facts,
			       coalesce(array_agg(key order by key) filter (where status = 'done'), '{}') as closed,
			       jsonb_object_agg(key, fact) filter (where status = 'done') as closed_facts
			from (
				select unmet_target.key, unmet_target.status,
				       ` + IssueBlockerFact(target, target+"_delivery", key) + ` as fact
				` + issueBlockersFrom(key, issueBlockerDeliveryJoin(target, targets, "true")) + `
			) blockers
		) admission`
}

func issueBlockersFrom(key, deliveryJoin string) string {
	return `from issue_links unmet_link join issues unmet_target on unmet_target.key = unmet_link.target_key` +
		deliveryJoin + `
		where unmet_link.issue_key = ` + key + ` and unmet_link.kind = 'blocked_by'`
}
