package workflowstore

import (
	"context"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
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

// ReadTaskLifecycle reads the stop boundary, current hold, and readmission evidence at the snapshot revision.
func ReadTaskLifecycle(ctx context.Context, q store.Queryer, issue string, seen func(string) bool) (*report.TaskLifecycle, error) {
	rows, err := q.Query(ctx, `with lifecycle_input(issue, cancelled_after) as not materialized (values ($1::text, 0)),
		lifecycle as (`+TaskLaunchLifecycleSQL+`), candidates as (
			select id, seq from lifecycle
			union
			select id, seq from events
			where issue_key = $1 and type in ('issue.updated', 'issue.closed')
				and (type = 'issue.closed' or payload ? 'todo_after_stop'
					or payload->'changed' @> '"parent"'::jsonb or payload ? 'legion_label_change'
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
	state.Readmission, err = readTaskReadmission(ctx, q, issue, max(fold.OwnStopSeq, state.CloseSeq))
	if err != nil {
		return nil, err
	}
	state.Readmission.ParentChangeSeq = fold.ParentChangeSeq
	state.Readmission.RootStartFenceSeq = max(state.Readmission.RootStartFenceSeq, fold.ParentChangeSeq, fold.LabelChangeSeq)
	return state, nil
}

func readTaskReadmission(ctx context.Context, q store.Queryer, issue string, after int64) (*report.TaskReadmission, error) {
	var fact report.TaskReadmission
	daemon := contracts.LegionDaemonSessionPrefix + strings.SplitN(issue, "-", 2)[0]
	err := q.QueryRow(ctx, taskReadmissionSQL, issue, daemon, after).Scan(&fact)
	return &fact, err
}

const taskReadmissionSQL = `
	with edits as materialized (
		select id, seq, type,
			payload->>'status' as status, nullif(payload->>'parent', '') as parent,
			type = 'issue.updated' as moved,
			coalesce(payload->'changed' @> '"closed_at"'::jsonb, false) as cleared,
			coalesce(actor->>'kind' = 'user' and actor->>'id' <> '', false) as person,
			coalesce(actor->>'kind' = 'session' and actor->>'id' = $2, false) as daemon,
			coalesce(payload->>'status_role' = 'controller', false) as controller,
			coalesce(payload->'labels', '[]'::jsonb) as labels,
			payload #>> '{close,disposition}' as disposition,
			payload #>> '{close,request_id}' as request_id, payload->>'closed_at' as closed_at
		from events where issue_key = $1 and (type in ('issue.created', 'issue.closed', 'issue.reopened')
			or type = 'issue.updated' and payload->'changed' @> '"status"'::jsonb)
	), verified as materialized (
		select id, seq, parent from edits where type = 'issue.closed' and status = 'done'
			and disposition = 'verified' and closed_at <> ''
			and request_id ~* '^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$'
			and (parent is null or daemon or person)
	), closed as (
		select * from verified order by seq desc limit 1
	), clear as (
		select e.* from edits e, closed c where e.seq > c.seq and e.moved order by e.seq limit 1
	), clear_authorized as (
		select id, seq from clear where cleared and (person or controller)
			and (status = 'todo' or parent is null and status in ('backlog', 'icebox', 'triage'))
	), todo as (
		select e.id, e.seq from edits e, closed c, clear_authorized a
		where e.seq >= a.seq and e.seq > $3::bigint and e.moved and e.status = 'todo'
			and e.parent is not distinct from c.parent
			and (e.person or e.controller and not e.daemon and (c.parent is not null or e.seq = a.seq))
			and (c.parent is not null or exists (
				select from jsonb_array_elements_text(case when jsonb_typeof(e.labels) = 'array'
					then e.labels else '[]'::jsonb end) label where lower(label) = 'legion'))
		order by e.seq desc limit 1
	), effects as materialized (
		select e.id, e.seq, e.type, e.payload
		from closed c, todo t, lateral (
			select id, seq, type, payload from events
			where issue_key = $1 and seq > c.seq and (
				type in ('result.recorded', 'result.retracted')
					and (c.parent is null or payload->>'check_issue' = $1 and payload->>'issue' = $1)
				or type = 'issue.stopped' and c.parent is not null and seq > t.seq)
			order by seq
			offset 0
		) e
	), retractions as (
		select id, seq, payload from effects where type = 'result.retracted'
	), failures as (
		select e.id, e.seq, exists (select from retractions r
			where r.seq > e.seq and r.payload->>'result_id' = e.payload->>'result_id'
				and r.payload->>'check_block_id' = e.payload->>'check_block_id'
				and coalesce(r.payload->>'commit_sha', '') in ('', e.payload->>'commit_sha')) as withdrawn
		from effects e, clear_authorized a
		where e.seq < a.seq and e.type = 'result.recorded' and e.payload->>'verdict' = 'fail'
	)
	select jsonb_build_object(
		'close', (select jsonb_build_object('event_id', id, 'sequence', seq) from closed),
		'close_was_root', coalesce((select parent is null from closed), false),
		'previous_verified_root_close_seq', coalesce((select max(v.seq) from verified v, closed c
			where v.parent is null and v.seq < c.seq), 0),
		'root_start_fence_seq', coalesce((select max(seq) from edits where type = 'issue.closed'
			or moved and not (daemon and status = 'in_progress')), 0),
		'invalid_root_move_seq', coalesce((select max(seq) from edits where moved
			and not (status in ('backlog', 'icebox', 'triage') or status = 'todo' and (person or controller or daemon))), 0),
		'close_clear', (select jsonb_build_object('event_id', id, 'sequence', seq) from clear_authorized),
		'todo', (select jsonb_build_object('event_id', id, 'sequence', seq) from todo),
		'failures', (select jsonb_agg(jsonb_build_object('event_id', id, 'sequence', seq) order by seq)
			from failures where not withdrawn),
		'withdrawn_failures', (select jsonb_agg(jsonb_build_object('event_id', id, 'sequence', seq) order by seq)
			from failures where withdrawn),
		'retractions', (select jsonb_agg(jsonb_build_object('event_id', id, 'sequence', seq) order by seq) from retractions),
		'reached_stops', (select jsonb_agg(jsonb_build_object('event_id', id, 'sequence', seq) order by seq)
			from effects where type = 'issue.stopped')
	)`
