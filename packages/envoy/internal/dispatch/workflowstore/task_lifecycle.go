package workflowstore

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TaskLaunchLifecycleSQL reads the lifecycle rows of the issue in lifecycle_input.
const TaskLaunchLifecycleSQL = `
	select l.id, l.seq, l.stops_work from workflow_task_issue_lifecycle l, lifecycle_input i where l.issue_key = i.issue
	union all
	select e.id, e.seq, true from events e, lifecycle_input i where e.issue_key = i.issue and e.type = 'issue.stopped'
	union all
	select e.id, e.seq, true from events e, lifecycle_input i where e.issue_key = i.issue and e.type = 'issue.closed'
		and e.payload #>> '{close,disposition}' = 'cancelled' and e.seq > i.cancelled_after`

// ReadTaskLifecycle reads the stop boundary and current hold at the snapshot's revision.
func ReadTaskLifecycle(ctx context.Context, q store.Queryer, issue string, seen func(string) bool) (*report.TaskLifecycle, error) {
	rows, err := q.Query(ctx, `with lifecycle_input(issue, cancelled_after) as not materialized (values ($1::text, 0)),
		lifecycle as (`+TaskLaunchLifecycleSQL+`), candidates as (
			select id, seq from lifecycle
			union
			select id, seq from events
			where issue_key = $1 and type in ('issue.updated', 'issue.closed')
				and (type = 'issue.closed' or payload ? 'todo_after_stop'
					or payload->'changed' @> '"status"'::jsonb and payload->>'status' in ('backlog', 'icebox', 'triage', 'todo')
					or payload->>'status_rights' = 'true' and payload->>'status' = 'backlog')
		)
		select e.id, e.seq, e.type, e.actor, e.payload
		from candidates f join events e on e.id = f.id order by f.seq`, issue)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var fold report.TaskLifecycleFold
	for rows.Next() {
		var event report.TaskLifecycleInput
		var actor model.Actor
		if err := rows.Scan(&event.ID, &event.Seq, &event.Type, &actor, &event.Payload); err != nil {
			return nil, err
		}
		event.Actor = report.TaskLifecycleActor{Kind: actor.Kind, ID: actor.ID}
		if err := fold.Apply(issue, event); err != nil {
			return nil, fmt.Errorf("read the lifecycle event %d of %s: %w", event.ID, issue, err)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	state := &fold.TaskLifecycle
	for _, fact := range []*report.TaskLifecycleEvent{state.Last, state.Holding, state.Resumed} {
		if fact == nil {
			continue
		}
		if fact.Parent != "" && !seen(fact.Parent) {
			fact.Parent = ""
		}
		if fact.By != "" && !seen(fact.By) {
			fact.By, fact.BySeq = "", 0
			if fact.Cause != "" {
				fact.Actor, fact.WriterRole = report.TaskLifecycleActor{}, ""
			}
		}
	}
	return state, nil
}
