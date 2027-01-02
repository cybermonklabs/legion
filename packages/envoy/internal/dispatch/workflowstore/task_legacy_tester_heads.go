package workflowstore

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// LegacyTesterHead identifies an earlier writer's receipt without proof of its tested head.
type LegacyTesterHead struct {
	Attempt     *TaskAttempt
	Placement   *report.Placement
	NeedsNotice bool
}

// LegacyTesterHeads finds earlier-writer receipts that stored the launch revision
// in place of a tested head. Only a waiting receipt whose pull can still receive
// checks gets a rerun notice.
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
		var held bool
		if err := q.QueryRow(ctx, legacyTesterHeadQuery, a.Report.ID, w.Issue).Scan(&held); err != nil {
			return nil, fmt.Errorf("identify the earlier writer of tester receipt %s: %w", a.Report.ID, err)
		}
		if !held {
			continue
		}
		waiting := state.decision == report.TaskWaiting && !w.testedPullsClosed(a, p, a.TestedCommit)
		waits = append(waits, LegacyTesterHead{Attempt: a, Placement: p, NeedsNotice: waiting})
	}
	return waits, nil
}

const legacyTesterAcceptanceEvent = `e.issue_key = r.issue_key and e.type = 'workflow.report.accepted'
	and e.payload->>'receipt' = r.id::text and e.payload->>'run' = r.run_id::text`

const legacyTesterAcceptanceWindow = `e.created_at >= tested.applied_at and r.awaiting_tested_pull_head is null`

// LegacyTesterStoredHeadNoticeOwed matches an earlier writer's waiting receipt r
// that stores the revision of its launch l in place of a tested head.
const LegacyTesterStoredHeadNoticeOwed = `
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
		select from jsonb_to_record(l.placement) p(pull_request integer, repository_id bigint, pull_id bigint)
		cross join lateral (
			select e.created_at from events e where ` + legacyTesterAcceptanceEvent + ` order by e.seq limit 1
		) e
		join schema_migrations tested on tested.version = 20261231045220
		where ` + legacyTesterAcceptanceWindow + `
		  and p.pull_request > 0 and p.repository_id > 0 and p.pull_id > 0
	)`

const legacyTesterHeadQuery = `
	select exists (
		select from workflow_run_reports r
		join lateral (
			select e.created_at
			from events e where ` + legacyTesterAcceptanceEvent + `
			order by e.seq limit 1
		) e on true
		join schema_migrations tested on tested.version = 20261231045220
		where r.id = $1 and r.issue_key = $2
		  and ` + legacyTesterAcceptanceWindow + `
	)`
