package workflowstore

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// LegacyTesterHead is an old waiting receipt whose launch revision has no retained proof for its pull.
// Recovered is set only where the first usable signed head can still be identified.
type LegacyTesterHead struct {
	Attempt   *TaskAttempt
	Placement *report.Placement
	Recovered string
}

// LegacyTesterHeads reads old live waits without changing their receipt. A later read or a former
// head alone cannot prove what signed intake recorded first. A surviving head and a signed claim
// in its same transaction can, provided no unaccounted-for claim may have come first.
func (w *TaskWorkflow) LegacyTesterHeads(ctx context.Context, q store.Queryer) ([]LegacyTesterHead, error) {
	if !w.Open {
		return nil, nil
	}
	var waits []LegacyTesterHead
	for i := range w.Attempts {
		a := &w.Attempts[i]
		launch, slot, state := a.LatestLaunch(), w.Slot(a.TaskKey), w.byAttempt[a.ID]
		if !a.Current || slot == nil || slot.ClosedAt != nil || slot.Cancelled || state.revokedByFold || state.imported ||
			a.Report == nil || a.Report.Commit != "" || a.CheckSerial != 0 ||
			state.decision != report.TaskWaiting || state.awaitingTestedPullHead || !w.TaskForAttempt(a).Testing() ||
			launch == nil || launch.Retired || launch.Placement == nil || uint64(launch.Number) != a.Report.Launch {
			continue
		}
		p := launch.Placement
		if p.RepositoryID <= 0 || p.PullID <= 0 || p.PullRequest <= 0 ||
			a.TestedCommit != "" && a.TestedCommit != p.Revision {
			continue
		}
		var known bool
		var head string
		err := q.QueryRow(ctx, legacyTesterHeadQuery, a.Report.ID, w.Issue, p.PullRequest, p.RepositoryID, p.PullID,
			p.Repository, p.Revision).Scan(&known, &head)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && known {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("read retained pull evidence for tester receipt %s: %w", a.Report.ID, err)
		}
		wait := LegacyTesterHead{Attempt: a, Placement: p}
		if a.TestedCommit == "" && commitid.Valid(head) && !commitid.Zero(head) {
			wait.Recovered = head
		}
		waits = append(waits, wait)
	}
	return waits, nil
}

// RepairLegacyTesterHeads pins the proved head before the issue's check settlement. Keep the
// stored decision and serial until the checks at that head decide the receipt.
func (w *TaskWorkflow) RepairLegacyTesterHeads(ctx context.Context, tx pgx.Tx) ([]LegacyTesterHead, error) {
	waits, err := w.LegacyTesterHeads(ctx, tx)
	if err != nil {
		return nil, err
	}
	for i, wait := range waits {
		if wait.Recovered == "" {
			continue
		}
		a := wait.Attempt
		tag, err := tx.Exec(ctx, `update workflow_run_reports set tested_commit = $2
			where id = $1 and tested_commit is null and task_decision = 'waiting'`, a.Report.ID, wait.Recovered)
		if err != nil {
			return nil, fmt.Errorf("pin the retained signed head for tester receipt %s: %w", a.Report.ID, err)
		}
		if tag.RowsAffected() == 1 {
			a.TestedCommit = wait.Recovered
		} else {
			waits[i].Recovered = ""
		}
	}
	return waits, nil
}

const legacySignedHeadVersion = `
	h.state = 'open' and h.closed_at is null and h.reopen_event_at is null
	and h.attribution_complete and h.read_via is null and h.verified_head_repository <> ''
	and h.checked_at = h.facts_at and h.facts_at > a.received_at
	and h.verified_repository_head_sha = h.head_sha and h.verified_repository_event_at = h.event_at
	and h.pull_repository_id > 0 and h.pull_request_id > 0
	and h.verified_repository_pull_repository_id = h.pull_repository_id
	and h.verified_repository_pull_request_id = h.pull_request_id`

const legacyTesterAcceptanceEvent = `e.issue_key = r.issue_key and e.type = 'workflow.report.accepted'
	and e.payload->>'receipt' = r.id::text and e.payload->>'run' = r.run_id::text`

const legacyTesterAcceptanceWindow = `e.created_at >= tested.applied_at and e.created_at < fixed.applied_at`

const legacyTesterLaunchHeadRecorded = `exists (
	select from pull_request_heads h
	where (h.number, h.pull_repository_id, h.pull_request_id) = (s.number, s.repository_id, s.pull_id)
	  and (h.head_sha = s.revision or exists (
		select from pull_request_former_heads f
		where f.repo = h.repo and f.number = h.number and f.head_sha = s.revision
		  and ((f.xmin = h.xmin and h.xmin::text::bigint > 2 and f.event_at = h.event_at and h.head_before_sha = f.head_sha)
		    or (s.observed_at_acceptance and h.state in ('open', 'merged') and h.issue_key = s.issue_key and h.attribution_complete
		      and f.event_at <= h.event_at
		      and (greatest(h.opened_at, case when h.state = 'open' then h.closed_at end) is null
		        or f.event_at > greatest(h.opened_at, case when h.state = 'open' then h.closed_at end))))
	  ))
)`

// LegacyTesterStoredHeadNoticeOwed matches the waiting receipt r and its launch l when the old
// report stores the launch revision without retained evidence that it was a head of the pull.
const LegacyTesterStoredHeadNoticeOwed = `
	r.commit_id = '' and not r.awaiting_tested_pull_head and coalesce(r.check_serial, 0) = 0
	and r.tested_commit = l.placement->>'revision'
	and exists (
		select from (
			select e.created_at from events e where ` + legacyTesterAcceptanceEvent + ` order by e.seq limit 1
		) e
		join schema_migrations fixed on fixed.version = 20270102081024
		join schema_migrations tested on tested.version = 20261231045220
		where ` + legacyTesterAcceptanceWindow + `
	)
	and not exists (
		select from workflow_task_imports i
		cross join lateral jsonb_array_elements(nullif(i.contents->'attempts', 'null'::jsonb)) imported(attempt)
		where i.issue_key = r.issue_key and imported.attempt->>'id' = r.run_id::text
	)
	and not exists (
		select from workflow_task_import_continuations c where c.issue_key = r.issue_key and c.run_id = r.run_id
	)
	and exists (
		select from jsonb_to_record(l.placement) p(pull_request integer, repository_id bigint, pull_id bigint, revision text)
		cross join lateral (values (r.issue_key, p.pull_request, p.repository_id, p.pull_id, p.revision,
		    (r.pull_repository_id, r.pull_request_id) = (p.repository_id, p.pull_id) and r.pull_identity_checked))
		  s(issue_key, number, repository_id, pull_id, revision, observed_at_acceptance)
		where s.number > 0 and s.repository_id > 0 and s.pull_id > 0 and not (` + legacyTesterLaunchHeadRecorded + `)
	)`

var legacyTesterHeadQuery = `
	with accepted as materialized (
		select r.tested_commit, r.received_at, e.created_at as accepted_at, e.seq as acceptance_seq, e.can_order,
		       (r.pull_repository_id, r.pull_request_id) = ($4, $5) and r.pull_identity_checked as observed_at_acceptance,
		       fixed.applied_at as upgrade_at
		from workflow_run_reports r
		join lateral (
			select e.created_at, e.seq, count(*) over () = 1 and e.xmin::text::bigint > 2 as can_order
			from events e where ` + legacyTesterAcceptanceEvent + `
			order by e.seq limit 1
		) e on true
		join schema_migrations fixed on fixed.version = 20270102081024
		join schema_migrations tested on tested.version = 20261231045220
		where r.id = $1 and r.issue_key = $2
		  and ` + legacyTesterAcceptanceWindow + `
	), exact as materialized (
		select h.*, h.xmin as written, lower($6::text) as assigned_name
		from pull_request_heads h
		where h.number = $3 and h.pull_repository_id = $4 and h.pull_request_id = $5
	), known as (
		select (` + legacyTesterLaunchHeadRecorded + `) as launch_head
		from accepted a
		cross join lateral (values ($2::text, $3::integer, $4::bigint, $5::bigint, $7::text, a.observed_at_acceptance))
		  s(issue_key, number, repository_id, pull_id, revision, observed_at_acceptance)
	), claims as materialized (
		select d.delivery_id, d.effect, d.xmin as written, d.applied_at
		from applied_deliveries d, accepted a
		where a.tested_commit is null and a.can_order
		  and least(a.received_at, a.accepted_at) - interval '1 minute' >= now() - interval '7 days'
		  and d.applied_at >= least(a.received_at, a.accepted_at) - interval '1 minute'
		  and d.effect in ('pull_request_head', 'pull_request_event')
	), issue_moves as materialized (
		select c.delivery_id, c.effect, e.seq, e.payload->>'repo' as repo, e.payload->>'number' as number,
		       e.payload->>'to' as credited_to
		from claims c join events e on e.xmin = c.written and e.created_at = c.applied_at
		where c.written::text::bigint > 2 and e.issue_key = $2 and e.type = 'issue.pull_request_attribution_changed'
	), candidate as (
		select h.head_sha, d.delivery_id, d.effect, d.applied_at, m.seq
		from claims d join exact h on h.written = d.written
		join issue_moves m using (delivery_id, effect)
		cross join accepted a
		cross join lateral (values (h.assigned_name, h.number, h.pull_repository_id, h.pull_request_id))
		  s(repo, number, repository_id, pull_id)
		where d.applied_at < a.upgrade_at and m.seq > a.acceptance_seq
		  and lower(m.repo) = lower(h.repo) and m.number = h.number::text and m.credited_to = $2
		  and h.issue_key = $2 and (` + legacySignedHeadVersion + `)
		  and not (` + taskPullSupersededByIncomplete + `)
		  and not exists (select from exact other where other.repo <> h.repo and other.event_at = h.event_at
		      and (other.head_sha, other.state, other.base_ref) is distinct from (h.head_sha, h.state, h.base_ref))
		order by m.seq limit 1
	)
	select known.launch_head and a.tested_commit is not null,
		coalesce((select c.head_sha from candidate c where not exists (
			select from claims d
			where (d.delivery_id, d.effect) <> (c.delivery_id, c.effect)
			  and d.applied_at <= c.applied_at + interval '1 minute'
			  and not exists (select from issue_moves m where (m.delivery_id, m.effect) = (d.delivery_id, d.effect)
			      and (m.seq < a.acceptance_seq or m.seq > c.seq))
			  and not exists (select from pull_request_heads h
			      where h.xmin = d.written and h.xmin::text::bigint > 2 and (` + legacySignedHeadVersion + `)
			        and (h.number, h.pull_repository_id, h.pull_request_id) <> ($3, $4, $5))
		)), '')
	from accepted a cross join known`
