package workflowstore

import (
	"context"
	_ "embed"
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
	TaskResumes       *bool                          `json:"task_resumes"`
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
	for _, fact := range []*report.TaskLifecycleEvent{state.Last, state.Holding, state.EffectiveStop, state.Resumed} {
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

// ReadTaskStopBindings adds the confirmed pre-Stop bindings of the affected executing team.
func ReadTaskStopBindings(ctx context.Context, q store.Queryer, issue, project string, lifecycle *report.TaskLifecycle) error {
	stops := lifecycle.ExecutionStops(issue)
	if len(stops) == 0 {
		return nil
	}
	ids := make([]int64, 0, len(stops))
	for _, stop := range stops {
		ids = append(ids, stop.ID)
	}
	rows, err := q.Query(ctx, `select stop.id, coalesce(array_agg(l.binding_id::text order by l.binding_id)
		filter (where l.binding_id is not null), '{}')
		from unnest($3::bigint[]) stop(id)
		left join workflow_task_attempts a on a.team_project = $2
			and coalesce(nullif(a.task->>'team_issue', ''), a.issue_key) = $1
		left join workflow_run_launches l on l.issue_key = a.issue_key and l.run_id = a.id
			and l.team_lifecycle_event_id < stop.id
		group by stop.id`, issue, project, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var bindings []string
		if err := rows.Scan(&id, &bindings); err != nil {
			return err
		}
		for _, event := range []*report.TaskLifecycleEvent{lifecycle.Last, lifecycle.Holding, lifecycle.EffectiveStop} {
			if event != nil && event.ID == id {
				event.CutBindings = &bindings
			}
		}
	}
	return rows.Err()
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
	case moved && event.Status == "backlog" && event.WriterRole == "managing_parent":
		event.Cause = "backlog"
	case stops && event.Status == "backlog" && payload.Rights && !moved:
		event.Cause, event.ExplicitStop = "backlog", true
	case stops:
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
		state.EffectiveStop = event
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
	if kind == "issue.updated" && (slices.Contains(payload.Changed, "parent") || payload.LegionLabelChange != "") {
		state.UnattributedTodo = nil
	}
	if kind != "issue.updated" || event.Status != "todo" || state.Holding == nil {
		return state
	}
	if moved {
		state.UnattributedTodo = nil
	}
	if payload.TaskResumes != nil {
		if !*payload.TaskResumes {
			return state
		}
	} else {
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

//go:embed task_readmission.sql
var taskReadmissionSQL string
