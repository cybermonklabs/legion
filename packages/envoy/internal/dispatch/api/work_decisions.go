package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *server) postWorkDecision(w http.ResponseWriter, r *http.Request) {
	body := v2Body[engineevent.EngineWorkDecisionRequest](r)
	if !s.requireWorkSession(w, r) {
		return
	}
	kinds := make([]string, len(body.Actions))
	ids := make([]string, len(body.Actions))
	var targets []string
	verify := make(map[string]bool)
	locksWorkTree := false
	var workSources []string
	var plans map[int]*engineevent.EnginePlanSelectAction
	key := r.PathValue("key")
	project := legionProjectOf(key)
	addSource := func(source *string) {
		if source != nil && *source != key && legionProjectOf(*source) == project {
			workSources = append(workSources, *source)
		}
	}
	for i, action := range body.Actions {
		var head struct {
			ActionID     string  `json:"action_id"`
			Kind         string  `json:"kind"`
			TargetIssue  string  `json:"target_issue"`
			Result       string  `json:"result"`
			TaskIssueKey *string `json:"task_issue_key"`
		}
		if err := json.Unmarshal(action, &head); err != nil || !workUUID(head.ActionID) || head.Kind == "" {
			writeError(w, r, apicode.StatusWriteInput, "each action must name its kind and action_id")
			return
		}
		kinds[i], ids[i] = head.Kind, head.ActionID
		if head.Kind == "close" {
			targets = append(targets, head.TargetIssue)
			verify[head.TargetIssue] = verify[head.TargetIssue] || head.Result == "verified"
		}
		locksWorkTree = locksWorkTree || head.Kind == "plan_select" || head.Kind == "session_request"
		addSource(head.TaskIssueKey)
		if head.Kind == "plan_select" {
			var plan engineevent.EnginePlanSelectAction
			if err := json.Unmarshal(action, &plan); err != nil {
				writeError(w, r, apicode.StatusWriteInput, "invalid plan selection")
				return
			}
			if plans == nil {
				plans = make(map[int]*engineevent.EnginePlanSelectAction)
			}
			plans[i] = &plan
			for _, task := range plan.Tasks {
				for _, need := range task.Needs {
					addSource(need.IssueKey)
				}
			}
		}
	}
	placements, err := s.preloadWorkDecisionCloses(r, body, targets, verify)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	selfStop := slices.Contains(kinds, "stop")
	if selfStop && (len(kinds) != 1 || len(body.ObligationIDs) == 0 || len(body.Defer) != 0) {
		writeError(w, r, apicode.StatusWriteInput, "A self-stop must be the only action and decide an overdue child obligation.")
		return
	}
	obligations := decisionObligationKeys(body)
	s.commitEngineRequest(w, r, r.PathValue("key"), engineRequest{
		ID: body.RequestID, Kind: "work_decision", RunEpoch: body.RunEpoch,
		ModeEpoch: body.ModeEpoch, ExpectedRevision: body.ExpectedRevision, MayClose: len(targets) != 0 || selfStop, CloseTargets: targets,
		ClosePlacement: placements, PublishEngineAnswer: true, LocksWorkTree: locksWorkTree || len(obligations) != 0,
		WorkSourceIssues: workSources, ObligationIDs: obligations,
		AuthorityEpoch: body.AuthorityEpoch,
	}, func(ctx context.Context, tx pgx.Tx, issue engineIssue, actor model.Actor) (string, error) {
		if actor.Credential.Holds(model.ScopeLegionStatus) {
			writer := issueWriter{actor: actor, credential: actor.Credential, callerProject: projectOfWorkActor(actor)}
			if !writer.provesProjectDaemon(issue.Project) || issue.Mode != "a1" || len(kinds) == 0 || len(body.ObligationIDs) != 0 || len(body.Defer) != 0 {
				return "writer_not_permitted", nil
			}
			for _, kind := range kinds {
				if kind != "task_terminal" {
					return "writer_not_permitted", nil
				}
			}
			return "", nil
		}
		if slices.Contains(kinds, "close") && issue.Custodian != actor.ID {
			return "writer_not_permitted", nil
		}
		if len(obligations) != 0 && issue.AuthorityEpoch != 0 {
			writer := issueWriter{actor: actor, credential: actor.Credential, callerProject: projectOfWorkActor(actor)}
			current, err := currentStatusArchitect(ctx, tx, writer, issue.Key)
			if err != nil {
				return "", err
			}
			if !current {
				return "authority_stale", nil
			}
		}
		return workCustodianReason(issue, actor), nil
	}, func(ctx context.Context, tx pgx.Tx, issue engineIssue, actor model.Actor) (engineevent.EngineHTTPAnswer, error) {
		return s.applyWorkDecision(ctx, tx, issue, actor, body, kinds, ids, plans)
	})
}

func (s *server) requireWorkSession(w http.ResponseWriter, r *http.Request) bool {
	actor, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return false
	}
	if !actor.Proven || !credentialProvesSession(actor) || actor.Credential == nil || actor.Credential.Delegated {
		writeError(w, r, apicode.StatusWriteNotPermitted, "this write needs its own session credential")
		return false
	}
	return true
}

func workCustodianReason(issue engineIssue, actor model.Actor) string {
	if actor.Credential.Holds(model.ScopeLegionStatus) || actor.ID != issue.Custodian {
		return "not_custodian"
	}
	return ""
}

func projectOfWorkActor(actor model.Actor) string {
	if actor.Project == nil {
		return ""
	}
	return *actor.Project
}

func workUUID(raw string) bool {
	id, err := uuid.Parse(raw)
	return err == nil && id != uuid.Nil
}

func advanceWorkRecord(ctx context.Context, tx pgx.Tx, key string, expected int64) (int64, bool, error) {
	var current int64
	if err := tx.QueryRow(ctx, `select coalesce((select record_revision from work_records where issue_key = $1), 0)`, key).Scan(&current); err != nil {
		return 0, false, err
	}
	if current != expected {
		return current, false, nil
	}
	var revision int64
	err := tx.QueryRow(ctx, `insert into work_records (issue_key, record_revision) values ($1,1)
		on conflict (issue_key) do update set record_revision = work_records.record_revision + 1
		returning record_revision`, key).Scan(&revision)
	return revision, err == nil, err
}

func committedWorkResult(value any) (engineevent.EngineHTTPAnswer, error) {
	result, err := encodeJSON(value)
	return engineevent.EngineHTTPAnswer{Answer: "committed", Result: result}, err
}

type workActionRefusal struct {
	reason string
	result any
}

func (r *workActionRefusal) Error() string { return r.reason }

func (s *server) applyWorkDecision(ctx context.Context, tx pgx.Tx, issue engineIssue, actor model.Actor, body engineevent.EngineWorkDecisionRequest, kinds, ids []string, plans map[int]*engineevent.EnginePlanSelectAction) (engineevent.EngineHTTPAnswer, error) {
	var zero engineevent.EngineHTTPAnswer
	overdue, stale, err := s.recheckOverdueChildDecisions(ctx, tx, issue, actor, decisionObligationKeys(body))
	if err != nil {
		return zero, err
	}
	if stale {
		return cancelledOverdueAnswer(), nil
	}
	stop := slices.Contains(kinds, "stop")
	if stop && !overdue {
		return engineAnswerRefused("writer_not_permitted"), nil
	}
	revision, moved, err := advanceWorkRecord(ctx, tx, issue.Key, body.ExpectedRecordRevision)
	if err != nil {
		return zero, err
	}
	if !moved {
		return engineAnswerRefused("record_revision_moved"), nil
	}
	decision := engineevent.EngineWorkDecision{
		DecisionID: body.RequestID, RecordRevision: revision, ObligationIDs: workList(body.ObligationIDs),
		Defer: workList(body.Defer), Actions: workList(body.Actions),
	}
	if _, err := tx.Exec(ctx, `insert into work_decisions (decision_id, issue_key, record_revision, payload) values ($1,$2,$3,$4)`,
		decision.DecisionID, issue.Key, revision, decision); err != nil {
		return zero, err
	}
	result := engineevent.EngineRequestWorkDecisionResult{
		DecisionID: decision.DecisionID, RecordRevision: revision,
		Actions:      make([]engineevent.EngineDecisionActionResult, 0, len(ids)),
		StepRequests: []engineevent.EngineDecisionStepRequest{},
	}
	for j, kind := range kinds {
		if _, err := tx.Exec(ctx, `insert into work_actions (action_id, decision_id, issue_key, kind) values ($1,$2,$3,$4)`, ids[j], decision.DecisionID, issue.Key, kind); err != nil {
			return zero, err
		}
		if kind == "stop" {
			result.Actions = append(result.Actions, engineevent.EngineDecisionActionResult{ActionID: ids[j]})
			continue
		}
		if kind == "close" {
			closeAnswer, err := s.applyWorkClose(ctx, tx, issue, actor, decision, body.Actions[j])
			if err != nil || closeAnswer.Answer == "refused" {
				return closeAnswer, err
			}
			result.Actions = append(result.Actions, engineevent.EngineDecisionActionResult{ActionID: ids[j]})
			continue
		}
		action, reason, err := s.applyWorkAction(ctx, tx, issue, actor, decision, kind, ids[j], body.AuthorityEpoch, body.Actions[j], plans[j])
		var refusal *workActionRefusal
		if errors.As(err, &refusal) {
			answer := engineAnswerRefused(refusal.reason)
			answer.Result, err = encodeJSON(refusal.result)
			return answer, err
		}
		if err != nil {
			return zero, err
		}
		if reason != "" {
			return engineAnswerRefused(reason), nil
		}
		result.Actions = append(result.Actions, action)
	}
	if err := s.disposeWorkObligations(ctx, tx, issue, actor, decision, ids); err != nil {
		return zero, err
	}
	if stop {
		before, err := s.loadIssue(ctx, tx, issue.Key)
		if err != nil {
			return zero, err
		}
		if _, err := s.applyEngineIssueStatus(ctx, tx, before, actor, "backlog", issueCloseCoreFact{
			requestID: decision.DecisionID, reason: "stop", issue: issue,
		}); err != nil {
			return zero, err
		}
	}
	if slices.Contains(kinds, "session_request") {
		if err := s.runBindingHooks(ctx, tx, issue, actor); err != nil {
			return zero, err
		}
		if err := s.refreshEngineCloseBasis(ctx, tx, issue.Key, actor); err != nil {
			return zero, err
		}
	}
	return committedWorkResult(result)
}

func (s *server) applyWorkAction(ctx context.Context, tx pgx.Tx, issue engineIssue, actor model.Actor, decision engineevent.EngineWorkDecision, kind, id string, authorityEpoch *int64, raw json.RawMessage, plan *engineevent.EnginePlanSelectAction) (engineevent.EngineDecisionActionResult, string, error) {
	result := engineevent.EngineDecisionActionResult{ActionID: id}
	switch kind {
	case "session_request":
		if issue.Mode != "a2" {
			return result, "", &workActionRefusal{reason: "writer_not_permitted"}
		}
		var action engineevent.EngineSessionRequestAction
		if err := json.Unmarshal(raw, &action); err != nil || action.TaskID == "" || action.Role == "" || action.Checkout.Repo == "" {
			return result, "", errorf(apicode.StatusWriteInput, "session_request needs a task, role and checkout")
		}
		var heads []engineevent.EnginePullRequestHead
		var moved bool
		if action.Role == "reviewer" || action.Role == "tester" {
			if action.Checkout.Commit == nil || !commitid.Valid(*action.Checkout.Commit) {
				return result, "", errorf(apicode.StatusWriteInput, "reviewer and tester requests require a checkout commit")
			}
			if action.Role == "reviewer" {
				var err error
				heads, moved, err = pinReviewHeads(ctx, tx, issue.Key, action.TaskID, action.Checkout)
				if err != nil {
					return result, "", err
				}
			}
		}
		taskIssue, refusal, err := workRequestTaskIssue(ctx, tx, issue, action)
		if err != nil {
			return result, "", err
		}
		if refusal != nil {
			return result, "", refusal
		}
		requestID, handle := uuid.NewString(), "rh_"+uuid.NewString()
		canonical := issue.Key
		if taskIssue != nil {
			canonical = *taskIssue
		}
		if err := moveWorkTask(ctx, tx, canonical, action.TaskID); err != nil {
			return result, "", err
		}
		var postPlanRole *string
		if action.Role == "retro" || action.Role == "merger" {
			postPlanRole = &action.Role
		}
		if _, err := tx.Exec(ctx, `insert into work_session_requests
			(request_id, issue_key, task_id, action_id, role, model, work_label, agent_key, run_epoch, mode_epoch, runtime_handle, brief, checkout, inputs, task_issue_key, post_plan_role)
			values ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16)`, requestID, issue.Key, action.TaskID, id,
			action.Role, action.Model, action.WorkLabel, action.AgentKey, issue.RunEpoch, issue.ModeEpoch, handle, action.Brief, action.Checkout, workList(action.Inputs), taskIssue, postPlanRole); err != nil {
			return result, "", err
		}
		if _, err := tx.Exec(ctx, `update work_delivery_sets set invalidated_at_revision = $3
			where issue_key=$1 and invalidated_at_revision is null and record_revision < $3
			and exists (select 1 from work_pr_bindings where issue_key=$1 and task_id=$2)`,
			issue.Key, action.TaskID, decision.RecordRevision); err != nil {
			return result, "", err
		}
		if err := s.attachReviewRound(ctx, tx, issue, actor, requestID, action.TaskID, heads, moved); err != nil {
			return result, "", err
		}
		if _, err := tx.Exec(ctx, `update work_actions set request_id = $2 where action_id = $1`, id, requestID); err != nil {
			return result, "", err
		}
		result.RequestID, result.RuntimeHandle = &requestID, &handle
		architect := engineevent.WorkSessionRequestedArchitect{RunEpoch: issue.RunEpoch, Mode: issue.Mode, ModeEpoch: issue.ModeEpoch}
		payload := &architect.Payload
		payload.RequestID, payload.Role, payload.RuntimeHandle, payload.AgentKey = requestID, action.Role, handle, action.AgentKey
		payload.RecordRevision, payload.DecisionID, payload.ActionID = decision.RecordRevision, decision.DecisionID, id
		payload.TaskID, payload.WorkLabel, payload.Model = action.TaskID, action.WorkLabel, action.Model
		payload.TaskIssueKey = taskIssue
		if authorityEpoch != nil {
			payload.AuthorityEpoch = *authorityEpoch
		}
		projected := engineevent.WorkSessionRequestedEngine{RunEpoch: issue.RunEpoch, Mode: issue.Mode, ModeEpoch: issue.ModeEpoch}
		projected.Payload.RequestID, projected.Payload.Role, projected.Payload.RuntimeHandle, projected.Payload.AgentKey = payload.RequestID, payload.Role, payload.RuntimeHandle, payload.AgentKey
		projected.Payload.RecordRevision, projected.Payload.AuthorityEpoch = payload.RecordRevision, payload.AuthorityEpoch
		return result, "", s.appendEngineWorkEvent(ctx, tx, issue, actor, engineevent.EngineEventWorkSessionRequested, architect, projected)
	case "session_cancel":
		var action engineevent.EngineSessionCancelAction
		if err := json.Unmarshal(raw, &action); err != nil || !validWorkUUID(action.RequestID) || strings.TrimSpace(action.Reason) == "" {
			return result, "", errorf(apicode.StatusWriteInput, "session_cancel needs a session request ID and a reason")
		}
		return result, "", s.cancelWorkSession(ctx, tx, issue, actor, decision, action)
	case "plan_select":
		if issue.Mode != "a2" || plan == nil {
			return result, "", errorf(apicode.StatusWriteInput, "invalid plan selection")
		}
		return result, "", s.selectA2WorkPlan(ctx, tx, issue, actor, decision, *plan)
	case "handover_acknowledge":
		var action engineevent.EngineHandoverAcknowledgeAction
		if err := json.Unmarshal(raw, &action); err != nil || action.ParentIssue == "" || issue.Mode != "a2" {
			return result, "", errorf(apicode.StatusWriteInput, "handover_acknowledge needs the receiving parent issue")
		}
		return result, "", acknowledgeWorkHandover(ctx, tx, issue, action.ParentIssue)
	case "task_terminal":
		var action engineevent.EngineTaskTerminalAction
		if err := json.Unmarshal(raw, &action); err != nil || action.TaskID == "" || (action.Outcome != "done" && action.Outcome != "cancelled") {
			return result, "", errorf(apicode.StatusWriteInput, "task_terminal needs a task and an outcome of done or cancelled")
		}
		if _, err := tx.Exec(ctx, `insert into work_tasks (issue_key, task_id, state, last_movement_at) values ($1,$2,$3,clock_timestamp())
			on conflict (issue_key, task_id) do update set state = excluded.state, last_movement_at = excluded.last_movement_at`,
			issue.Key, action.TaskID, action.Outcome); err != nil {
			return result, "", err
		}
		architect := engineevent.WorkTaskTerminalArchitect{RunEpoch: issue.RunEpoch, Mode: issue.Mode, ModeEpoch: issue.ModeEpoch}
		payload := &architect.Payload
		payload.TaskID, payload.Outcome, payload.Reason = action.TaskID, action.Outcome, action.Reason
		payload.DecisionID, payload.RecordRevision = decision.DecisionID, decision.RecordRevision
		return result, "", s.appendEngineWorkEvent(ctx, tx, issue, actor, engineevent.EngineEventWorkTaskTerminal, architect, nil)
	default:
		return result, "", errorf(apicode.StatusWriteInput, "unsupported work action")
	}
}

func moveWorkTask(ctx context.Context, tx pgx.Tx, key, task string) error {
	_, err := tx.Exec(ctx, `insert into work_tasks (issue_key, task_id, last_movement_at) values ($1,$2,clock_timestamp())
		on conflict (issue_key, task_id) do update set last_movement_at = excluded.last_movement_at`, key, task)
	return err
}

func (s *server) disposeWorkObligations(ctx context.Context, tx pgx.Tx, issue engineIssue, actor model.Actor, decision engineevent.EngineWorkDecision, ids []string) error {
	deferred := make(map[string]struct{}, len(decision.Defer))
	for _, deferral := range decision.Defer {
		until, err := time.Parse(time.RFC3339Nano, deferral.Until)
		if err != nil || !workUUID(deferral.ObligationID) {
			return errorf(apicode.StatusWriteInput, "deferral needs an obligation and deadline")
		}
		architect := engineevent.WorkObligationOpenedArchitect{RunEpoch: issue.RunEpoch, Mode: issue.Mode, ModeEpoch: issue.ModeEpoch}
		payload := &architect.Payload
		payload.ObligationID, payload.Deadline = deferral.ObligationID, workTime(until)
		var owed time.Time
		err = tx.QueryRow(ctx, `update work_obligations set deadline = $3, record_revision = $4
			where addressed_issue = $1 and obligation_id = $2 and state = 'open'
			returning owed_since, kind, source_kind, source_id, subject_issue`, issue.Key, deferral.ObligationID, until, decision.RecordRevision).
			Scan(&owed, &payload.Kind, &payload.SourceKind, &payload.SourceID, &payload.SubjectIssue)
		if errors.Is(err, pgx.ErrNoRows) {
			return errorf(apicode.StatusWriteInput, "only an open obligation of this issue may be deferred")
		}
		if err != nil {
			return err
		}
		payload.OwedSince = workTime(owed)
		projected := engineevent.WorkObligationOpenedEngine{RunEpoch: issue.RunEpoch, Mode: issue.Mode, ModeEpoch: issue.ModeEpoch}
		projected.Payload.ObligationID, projected.Payload.OwedSince, projected.Payload.Deadline = payload.ObligationID, payload.OwedSince, payload.Deadline
		if err := s.appendEngineWorkEvent(ctx, tx, issue, actor, engineevent.EngineEventWorkObligationOpened, architect, projected); err != nil {
			return err
		}
		deferred[deferral.ObligationID] = struct{}{}
	}
	for _, id := range decision.ObligationIDs {
		if _, keep := deferred[id]; keep {
			continue
		}
		if !workUUID(id) {
			return errorf(apicode.StatusWriteInput, "obligation_id must be a UUID")
		}
		written, err := tx.Exec(ctx, `update work_obligations set state = 'decided', record_revision = $3
			where addressed_issue = $1 and obligation_id = $2 and state = 'open'`, issue.Key, id, decision.RecordRevision)
		if err != nil {
			return err
		}
		if written.RowsAffected() == 0 {
			var resolvedByBinding bool
			err := tx.QueryRow(ctx, `select exists (select 1 from work_obligations
				where addressed_issue=$1 and obligation_id=$2 and kind='pull_request_unbound' and state='cancelled'
				and cancel_reason='premise_stale' and record_revision=$3)`, issue.Key, id, decision.RecordRevision).Scan(&resolvedByBinding)
			if err != nil {
				return err
			}
			if resolvedByBinding {
				continue
			}
			return errorf(apicode.StatusWriteInput, "only an open obligation of this issue may be decided")
		}
		architect := engineevent.WorkObligationDecidedArchitect{RunEpoch: issue.RunEpoch, Mode: issue.Mode, ModeEpoch: issue.ModeEpoch}
		architect.Payload.ObligationID, architect.Payload.DecisionID, architect.Payload.ActionIDs = id, decision.DecisionID, ids
		projected := engineevent.WorkObligationDecidedEngine{RunEpoch: issue.RunEpoch, Mode: issue.Mode, ModeEpoch: issue.ModeEpoch}
		projected.Payload.ObligationID, projected.Payload.DecisionID = id, decision.DecisionID
		if err := s.appendEngineWorkEvent(ctx, tx, issue, actor, engineevent.EngineEventWorkObligationDecided, architect, projected); err != nil {
			return err
		}
	}
	return nil
}
