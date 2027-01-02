package workflowstore

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// LegacyTesterHead identifies an earlier writer's receipt without proof of its tested head.
type LegacyTesterHead struct {
	Attempt     *TaskAttempt
	Placement   *report.Placement
	NeedsNotice bool
}

// LegacyTesterHeads finds the receipts whose launch revision cannot be shown to have been
// the head when Dispatch accepted them. The rerun notice is for a waiting receipt
// whose pull can still receive checks.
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
			(state.decision != report.TaskWaiting && state.decision != report.TaskStale) || !w.TaskForAttempt(a).Testing() ||
			launch == nil || launch.Retired || launch.Placement == nil || uint64(launch.Number) != a.Report.Launch {
			continue
		}
		p := launch.Placement
		if p.RepositoryID <= 0 || p.PullID <= 0 || p.PullRequest <= 0 ||
			a.TestedCommit == "" || a.TestedCommit != p.Revision {
			continue
		}
		var known bool
		err := q.QueryRow(ctx, legacyTesterHeadQuery, a.Report.ID, w.Issue, p.PullRequest, p.RepositoryID, p.PullID,
			p.Repository, p.Revision).Scan(&known)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && known {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("read retained pull evidence for tester receipt %s: %w", a.Report.ID, err)
		}
		waiting := state.decision == report.TaskWaiting && !w.testedPullsClosed(a, p, a.TestedCommit)
		waits = append(waits, LegacyTesterHead{Attempt: a, Placement: p, NeedsNotice: waiting})
	}
	return waits, nil
}

const legacyTesterAcceptanceEvent = `e.issue_key = r.issue_key and e.type = 'workflow.report.accepted'
	and e.payload->>'receipt' = r.id::text and e.payload->>'run' = r.run_id::text`

const legacyTesterAcceptanceWindow = `e.created_at >= tested.applied_at and r.awaiting_tested_pull_head is null`

var legacyTesterLaunchHeadRecorded = `exists (
	with exact as (
		select h.repo, h.number, h.head_sha, h.state, h.event_at,
		       greatest(h.opened_at, case when h.state = 'open' then h.closed_at end) as opened_at
		from pull_request_heads h
		where (h.number, h.pull_repository_id, h.pull_request_id) = (s.number, s.repository_id, s.pull_id)
		  and not (` + taskPullSupersededByIncomplete + `)
		order by h.event_at desc nulls last, h.repo collate "C" limit 1
	), movements as materialized (
		select m.event_at, min(m.head_sha) as head_sha, max(m.before_sha) filter (where m.signed) as before_sha,
		       min(m.recorded_at) filter (where m.signed) as recorded_at,
		       count(distinct m.head_sha) = 1 and count(*) filter (where m.signed) = 1
		        and (m.event_at > h.opened_at or h.opened_at is null or bool_or(m.starts_lifetime)) as signed
		from pull_request_head_movements m cross join exact h
		where (m.number, m.repository_id, m.pull_id) = (s.number, s.repository_id, s.pull_id)
		  and (h.opened_at is null or m.event_at >= h.opened_at)
		group by m.event_at, h.opened_at
	)
	select from exact h
	cross join lateral (
		select * from movements m where m.event_at <= s.accepted_at order by m.event_at desc limit 1
	) arrived
	left join lateral (
		select * from movements m where m.event_at > s.accepted_at order by m.event_at limit 1
	) replaced on true
	where h.state in ('open', 'merged')
	  and arrived.signed and arrived.head_sha = s.revision and arrived.recorded_at <= s.accepted_at
	  and not exists (
		select from pull_request_heads other
		where (other.number, other.pull_repository_id, other.pull_request_id) = (s.number, s.repository_id, s.pull_id)
		  and other.event_at is not distinct from h.event_at and other.repo <> h.repo
		  and (other.head_sha, other.state) is distinct from (h.head_sha, h.state)
	  )
	  and (
		(replaced.event_at is null and h.head_sha = s.revision)
		or (replaced.signed and replaced.before_sha = s.revision)
	  )
)`

// LegacyTesterStoredHeadNoticeOwed matches the waiting receipt r and its launch l when the old
// report stores the launch revision without retained evidence that it was the head at acceptance.
var LegacyTesterStoredHeadNoticeOwed = `
	r.commit_id = '' and coalesce(r.check_serial, 0) = 0
	and r.tested_commit = l.placement->>'revision'
	and not exists (
		select from workflow_task_imports i
		cross join lateral jsonb_array_elements(nullif(i.contents->'attempts', 'null'::jsonb)) imported(attempt)
		where i.issue_key = r.issue_key and imported.attempt->>'id' = r.run_id::text
	)
	and not exists (
		select from workflow_task_import_continuations c where c.issue_key = r.issue_key and c.run_id = r.run_id
	)
	and exists (
		select from jsonb_to_record(l.placement) p(repository text, pull_request integer, repository_id bigint, pull_id bigint, revision text)
		cross join lateral (
			select e.created_at from events e where ` + legacyTesterAcceptanceEvent + ` order by e.seq limit 1
		) e
		join schema_migrations tested on tested.version = 20261231045220
		cross join lateral (values (lower(p.repository), p.pull_request, p.repository_id, p.pull_id, p.revision, e.created_at))
		  s(repo, number, repository_id, pull_id, revision, accepted_at)
		where ` + legacyTesterAcceptanceWindow + `
		  and s.number > 0 and s.repository_id > 0 and s.pull_id > 0 and not (` + legacyTesterLaunchHeadRecorded + `)
	)`

var legacyTesterHeadQuery = `
	with accepted as materialized (
		select e.created_at as accepted_at
		from workflow_run_reports r
		join lateral (
			select e.created_at
			from events e where ` + legacyTesterAcceptanceEvent + `
			order by e.seq limit 1
		) e on true
		join schema_migrations tested on tested.version = 20261231045220
		where r.id = $1 and r.issue_key = $2
		  and ` + legacyTesterAcceptanceWindow + `
	)
	select (` + legacyTesterLaunchHeadRecorded + `)
	from accepted a
	cross join lateral (values (lower($6::text), $3::integer, $4::bigint, $5::bigint, $7::text, a.accepted_at))
	  s(repo, number, repository_id, pull_id, revision, accepted_at)`
