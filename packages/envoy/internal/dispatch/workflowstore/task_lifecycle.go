package workflowstore

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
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

type taskLifecyclePayload struct {
	Status            string                         `json:"status"`
	Parent            string                         `json:"parent"`
	Labels            []string                       `json:"labels"`
	Changed           []string                       `json:"changed"`
	WriterRole        string                         `json:"status_role"`
	Rights            bool                           `json:"status_rights"`
	LegionLabelChange string                         `json:"legion_label_change"`
	TodoAfterStop     json.RawMessage                `json:"todo_after_stop"`
	Notice            model.IssueStoppedEventPayload `json:"-"`
}

// ReadTaskLifecycle reads the stop boundary, current hold, and readmission evidence at the snapshot revision.
func ReadTaskLifecycle(ctx context.Context, q store.Queryer, issue string, bound bool, seen func(string) bool) (*report.TaskLifecycle, error) {
	rows, err := q.Query(ctx, `with lifecycle_input(issue, cancelled_after) as not materialized (values ($1::text, 0)),
		lifecycle as (`+TaskLaunchLifecycleSQL+`), candidates as (
			select id, seq, stops_work from lifecycle
			union all
			select id, seq, false from events
			where issue_key = $1 and type in ('issue.updated', 'issue.closed')
				and (type = 'issue.closed' or payload ? 'todo_after_stop'
					or payload->'changed' @> '"parent"'::jsonb or payload ? 'legion_label_change'
					or payload->'changed' @> '"status"'::jsonb and payload->>'status' in ('backlog', 'icebox', 'triage', 'todo')
					or payload->>'status_rights' = 'true' and payload->>'status' = 'backlog')
		), facts as (
			select id, seq, bool_or(stops_work) as stops_work from candidates group by id, seq
		)
		select e.id, e.seq, e.type, e.actor, e.payload, f.stops_work
		from facts f join events e on e.id = f.id order by f.seq`, issue)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var state report.TaskLifecycle
	var parentChangeSeq, labelChangeSeq, ownStopSeq int64
	for rows.Next() {
		var event report.TaskLifecycleEvent
		var kind string
		var actor model.Actor
		var payload taskLifecyclePayload
		var raw json.RawMessage
		var stops bool
		if err := rows.Scan(&event.ID, &event.Seq, &kind, &actor, &raw, &stops); err != nil {
			return nil, err
		}
		var target any = &payload
		if kind == "issue.stopped" {
			target = &payload.Notice
		}
		if err := json.Unmarshal(raw, target); err != nil {
			return nil, fmt.Errorf("read the lifecycle event %d of %s: %w", event.ID, issue, err)
		}
		event.Actor = report.TaskLifecycleActor{Kind: actor.Kind, ID: actor.ID}
		event.Status, event.Parent, event.WriterRole = payload.Status, payload.Parent, payload.WriterRole
		event.Labeled = slices.ContainsFunc(payload.Labels, func(label string) bool { return strings.EqualFold(label, "legion") })
		state = foldTaskLifecycle(state, issue, kind, &event, payload, stops, bound && payload.Parent != "")
		if kind == "issue.updated" && slices.Contains(payload.Changed, "parent") {
			parentChangeSeq = event.Seq
		}
		if payload.LegionLabelChange != "" {
			labelChangeSeq = event.Seq
		}
		if event.By == issue && (event.Cause == "backlog" || event.Cause == "label_removed") {
			ownStopSeq = event.Seq
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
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
	state.Readmission, err = readTaskReadmission(ctx, q, issue, max(ownStopSeq, state.CloseSeq), bound, parentChangeSeq)
	if err != nil {
		return nil, err
	}
	state.Readmission.ParentChangeSeq = parentChangeSeq
	state.Readmission.RootStartFenceSeq = max(state.Readmission.RootStartFenceSeq, parentChangeSeq, labelChangeSeq)
	return &state, nil
}

func foldTaskLifecycle(state report.TaskLifecycle, issue, kind string, event *report.TaskLifecycleEvent, payload taskLifecyclePayload, stops, child bool) report.TaskLifecycle {
	moved := slices.Contains(payload.Changed, "status")
	person := event.Actor.Kind == "user" && event.Actor.ID != ""
	controller := event.WriterRole == "controller"
	switch {
	case kind == "issue.stopped":
		event.By, event.BySeq, event.Cause = payload.Notice.By, payload.Notice.BySeq, payload.Notice.Cause
	case kind == "issue.closed":
		state.CloseSeq = event.Seq
		state.UnattributedTodo = nil
		if stops {
			event.Cause = "cancelled"
		}
	case payload.LegionLabelChange == "removed":
		event.Cause = "label_removed"
	case event.Status == "backlog" && payload.Rights && !moved:
		event.Cause, event.ExplicitStop = "backlog", true
	case stops || moved && slices.Contains([]string{"backlog", "icebox", "triage"}, event.Status):
		event.Cause = "backlog"
	}
	if event.Cause != "" {
		if kind != "issue.stopped" {
			event.By, event.BySeq = issue, event.Seq
		}
		state.Last = event
		state.UnattributedTodo = nil
		if event.WriterRole == "managing_parent" && !event.ExplicitStop && event.Cause == "backlog" {
			return state
		}
		if state.Holding == nil {
			state.Holding = event
		}
		if state.Holding.By == event.By || kind == "issue.stopped" {
			state.HoldSeq = event.Seq
		}
		if state.Holding != event && sessionOwnsLifecycleStop(state.Holding, issue) &&
			(kind == "issue.stopped" || event.Actor != state.Holding.Actor || controller) {
			if kind != "issue.stopped" && (person || controller) {
				state.Holding = event
			} else {
				held := *state.Holding
				held.Actor, held.WriterRole = report.TaskLifecycleActor{}, ""
				state.Holding = &held
			}
		}
		return state
	}
	if kind != "issue.updated" || event.Status != "todo" || state.Holding == nil {
		return state
	}
	proof, _ := strconv.ParseInt(string(payload.TodoAfterStop), 10, 64)
	if !child && moved && !controller && event.Actor.Kind == "session" {
		project, ok := contracts.IssueProject(issue)
		if ok && event.Actor.ID == contracts.LegionDaemonSessionPrefix+project {
			state.UnattributedTodo = &report.TaskLifecycleEventRef{ID: event.ID, Seq: event.Seq}
			return state
		}
	}
	if person && proof > 0 && proof == state.HoldSeq {
		event.StopProof = proof
	} else if !moved || !person && !(child && (controller || sessionOwnsLifecycleStop(state.Holding, issue) && event.Actor == state.Holding.Actor)) {
		return state
	}
	event.By, event.BySeq, event.ClearsSeq = state.Holding.By, state.Holding.BySeq, state.HoldSeq
	state.Holding, state.Resumed, state.HoldSeq = nil, event, 0
	state.UnattributedTodo = nil
	return state
}

func sessionOwnsLifecycleStop(event *report.TaskLifecycleEvent, issue string) bool {
	return event.By == issue && event.Actor.Kind == "session" && event.Actor.ID != "" && event.WriterRole != "controller"
}

func readTaskReadmission(ctx context.Context, q store.Queryer, issue string, after int64, bound bool, parentChange int64) (*report.TaskReadmission, error) {
	var fact report.TaskReadmission
	daemon := contracts.LegionDaemonSessionPrefix + strings.SplitN(issue, "-", 2)[0]
	err := q.QueryRow(ctx, taskReadmissionSQL, issue, daemon, after, bound, parentChange).Scan(&fact)
	return &fact, err
}

const taskReadmissionSQL = `
	with edits as materialized (
		select id, seq, type,
			payload->>'status' as status, nullif(payload->>'parent', '') as parent,
			payload->>'parent' is null or payload->>'parent' = '' or not $4::boolean and seq > $5::bigint as root,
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
		select id, seq, parent, root from edits where type = 'issue.closed' and status = 'done'
			and disposition = 'verified' and closed_at <> ''
			and request_id ~* '^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$'
			and (root or daemon or person)
	), closed as (
		select * from verified order by seq desc limit 1
	), clear as (
		select e.*, c.root as closed_as_root from edits e, closed c where e.seq > c.seq and e.moved order by e.seq limit 1
	), clear_authorized as (
		select id, seq from clear where cleared and (person or controller)
			and (status = 'todo' or closed_as_root and status in ('backlog', 'icebox', 'triage'))
	), todo as (
		select e.id, e.seq from edits e, closed c, clear_authorized a
		where e.seq >= a.seq and e.seq > $3::bigint and e.moved and e.status = 'todo'
			and e.parent is not distinct from c.parent
			and (e.person or e.controller and not e.daemon and (not c.root or e.seq = a.seq))
			and (not c.root or exists (
				select from jsonb_array_elements_text(case when jsonb_typeof(e.labels) = 'array'
					then e.labels else '[]'::jsonb end) label where lower(label) = 'legion'))
		order by e.seq desc limit 1
	), effects as materialized (
		select e.id, e.seq, e.type, e.payload
		from closed c, todo t, lateral (
			select id, seq, type, payload from events
			where issue_key = $1 and seq > c.seq and (
				type in ('result.recorded', 'result.retracted')
					and (c.root or payload->>'check_issue' = $1 and payload->>'issue' = $1)
				or type = 'issue.stopped' and not c.root and seq > t.seq)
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
		'close_was_root', coalesce((select root from closed), false),
		'previous_verified_root_close_seq', coalesce((select max(v.seq) from verified v, closed c
			where v.root and v.seq < c.seq), 0),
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
