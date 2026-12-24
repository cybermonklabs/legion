package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workrecord"
)

const (
	actionSessionRequest = "session_request"
	actionClose          = "close"
	closeReads           = 3
)

type workAction struct {
	id      string
	kind    string
	raw     json.RawMessage
	session engineevent.EngineSessionRequestAction
}

func readWorkActions(raw []engineevent.EngineDecisionAction) ([]workAction, error) {
	actions := make([]workAction, 0, len(raw))
	seen := make(map[string]bool, len(raw))
	for _, item := range raw {
		var head struct {
			ActionID string `json:"action_id"`
			Kind     string `json:"kind"`
		}
		if err := json.Unmarshal(item, &head); err != nil {
			return nil, errorf(apicode.InvalidBody, "read a decision action: %v", err)
		}
		if seen[head.ActionID] {
			return nil, errorf(apicode.InvalidBody, "action %s is named twice", head.ActionID)
		}
		seen[head.ActionID] = true
		action := workAction{id: head.ActionID, kind: head.Kind, raw: item}
		if head.Kind == actionSessionRequest {
			decoder := json.NewDecoder(bytes.NewReader(item))
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(&action.session); err != nil {
				return nil, errorf(apicode.InvalidBody, "read session request %s: %v", head.ActionID, err)
			}
		}
		actions = append(actions, action)
	}
	return actions, nil
}

func (s *server) postWorkDecision(w http.ResponseWriter, r *http.Request) {
	body := v2Body[engineevent.EngineWorkDecisionRequest](r)
	actions, err := readWorkActions(body.Actions)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	req := engineRequest{kind: "work_decision", runEpoch: body.RunEpoch, modeEpoch: body.ModeEpoch, expectedRecordRevision: body.ExpectedRecordRevision, actor: body.Actor}
	for _, action := range actions {
		if action.kind == actionClose {
			s.closeWithDecision(w, r, req, body, actions)
			return
		}
	}
	s.commitEngineRequest(w, r, req, func(ctx context.Context, tx pgx.Tx, issue workrecord.Issue, actor model.Actor, requestID string, _ int64) (engineCommit, error) {
		result, published, err := s.applyWorkDecision(ctx, tx, issue, actor, requestID, body, actions)
		return engineCommit{result: result, published: published}, err
	})
}

func (s *server) applyWorkDecision(
	ctx context.Context, tx pgx.Tx, issue workrecord.Issue, actor model.Actor, requestID string,
	body engineevent.EngineWorkDecisionRequest, actions []workAction,
) (engineevent.EngineWorkDecisionResult, []model.Event, error) {
	result := engineevent.EngineWorkDecisionResult{DecisionID: requestID, Actions: []engineevent.EngineDecisionActionResult{}}
	revision, err := advanceWorkRecord(ctx, tx, issue.Key)
	if err != nil {
		return result, nil, err
	}
	decision := engineevent.EngineWorkDecision{
		DecisionID: requestID, RecordRevision: revision,
		ObligationIDs: nonNilList(body.ObligationIDs), Actions: nonNilList(body.Actions),
	}
	if _, err := tx.Exec(ctx, `insert into work_decisions (decision_id, issue_key, record_revision, payload) values ($1, $2, $3, $4)`,
		requestID, issue.Key, revision, decision); err != nil {
		return result, nil, err
	}
	for _, id := range body.ObligationIDs {
		decided, err := tx.Exec(ctx, `update work_obligations set state = 'decided', record_revision = $3
			where issue_key = $1 and obligation_id::text = $2 and state = 'open'`, issue.Key, id, revision)
		if err != nil {
			return result, nil, err
		}
		if decided.RowsAffected() == 0 {
			return result, nil, errorf(apicode.InvalidBody, "obligation %s is no open obligation of %s", id, issue.Key)
		}
	}
	var published []model.Event
	for _, action := range actions {
		answered := engineevent.EngineDecisionActionResult{ActionID: action.id}
		var handle *string
		if action.kind == actionSessionRequest {
			if err := refuseUnknownInputs(ctx, tx, issue.Key, action.session.Inputs); err != nil {
				return result, nil, err
			}
			handle = new("rh_" + uuid.NewString())
		}
		inserted, err := tx.Exec(ctx, `insert into work_actions (action_id, decision_id, issue_key, kind, payload, run_epoch, mode_epoch, runtime_handle)
			values ($1, $2, $3, $4, $5, $6, $7, $8) on conflict (action_id) do nothing`,
			action.id, requestID, issue.Key, action.kind, action.raw, issue.RunEpoch, issue.ModeEpoch, handle)
		if err != nil {
			return result, nil, err
		}
		if inserted.RowsAffected() == 0 {
			return result, nil, errorf(apicode.InvalidBody, "action_id %s names an action of an earlier decision", action.id)
		}
		if action.kind == actionSessionRequest {
			event, err := s.requestSession(ctx, tx, issue, actor, requestID, revision, action.session, *handle)
			if err != nil {
				return result, nil, err
			}
			published = append(published, event)
			answered.RequestID, answered.RuntimeHandle = &action.id, handle
		}
		result.Actions = append(result.Actions, answered)
	}
	return result, published, nil
}

func (s *server) requestSession(
	ctx context.Context, tx pgx.Tx, issue workrecord.Issue, actor model.Actor, decisionID string, revision int64,
	action engineevent.EngineSessionRequestAction, handle string,
) (model.Event, error) {
	if changesDelivery(action.Role) {
		if _, err := tx.Exec(ctx, `update work_delivery_sets set invalidated_at_revision = $3
			where issue_key = $1 and invalidated_at_revision is null
			  and pull_requests @> jsonb_build_array(jsonb_build_object('task_id', $2::text))`,
			issue.Key, action.TaskID, revision); err != nil {
			return model.Event{}, err
		}
	}
	return workrecord.AppendEvent(ctx, tx, s.deps.Events, issue, actor, engineevent.EventWorkSessionRequested, engineevent.WorkSessionRequestedPayload{
		RunEpoch: issue.RunEpoch, Mode: issue.Mode, ModeEpoch: issue.ModeEpoch, RecordRevision: revision,
		DecisionID: decisionID, RequestID: action.ActionID, RuntimeHandle: handle, Role: action.Role, Model: action.Model,
		TaskID: action.TaskID, WorkLabel: action.WorkLabel, AgentKey: action.AgentKey,
	})
func changesDelivery(role string) bool {
	return role != "retro" && role != "merger"
}

}

func refuseUnknownInputs(ctx context.Context, tx pgx.Tx, key string, inputs []engineevent.UUID) error {
	if len(inputs) == 0 {
		return nil
	}
	var known int
	if err := tx.QueryRow(ctx, `select count(*) from handoffs where issue_key = $1 and id::text = any($2)`, key, inputs).Scan(&known); err != nil {
		return err
	}
	if known != len(inputs) {
		return errorf(apicode.InvalidBody, "an input names no report of %s", key)
	}
	return nil
}

func nonNilList[T any](values []T) []T {
	if values == nil {
		return []T{}
	}
	return values
}

type engineRefusal struct{ reason string }

func (e engineRefusal) Error() string { return "refused: " + e.reason }

func (s *server) closeWithDecision(w http.ResponseWriter, r *http.Request, req engineRequest, body engineevent.EngineWorkDecisionRequest, actions []workAction) {
	ctx := r.Context()
	requestID, err := engineRequestID(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	writer, err := s.engineWriter(r, req)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	actor := writer.actor
	key := r.PathValue("key")
	var basis engineCloseBasis
	var result engineevent.EngineWorkDecisionResult
	var checks closeChecks
	done := "done"
	call := issueWriteCall{
		writer: writer, key: key, fields: updateIssueInput{Status: &done},
		outliving: outlivingTheClient(r), adviceRoute: routeName(ctx),
		engineClose: func(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger) error {
			issue, err := workrecord.ReadIssue(ctx, tx, key)
			if err != nil {
				return err
			}
			revision, err := workrecord.RecordRevision(ctx, tx, key)
			if err != nil {
				return err
			}
			refusal, err := s.engineFence(ctx, tx, issue, actor, req, revision)
			if err != nil {
				return err
			}
			if refusal != "" {
				return engineRefusal{reason: refusal}
			}
			result, _, err = s.applyWorkDecision(ctx, tx, issue, actor, requestID, body, actions)
			if err != nil {
				return err
			}
			basis, err = s.engineCloseBasis(ctx, tx, issue, checks)
			if err != nil {
				return err
			}
			if !basis.holds() {
				return engineRefusal{reason: refusedCloseBasisUnmet}
			}
			if _, err := s.persistCloseBasis(ctx, tx, issue, basis); err != nil {
				return err
			}
			encoded, err := json.Marshal(result)
			if err != nil {
				return err
			}
			return ledger.AfterWrites(func(b *store.WriteBatch) error {
				return queueEngineAnswerRecovery(ctx, b, key, engineevent.EngineRequestAnswer{
					RequestID: requestID, RequestKind: req.kind, Answer: "committed", Result: encoded,
				})
			})
		},
	}
	var written issueWriteResult
	for range closeReads {
		if checks, err = s.closeChecks(ctx, key); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if written, err = s.writeIssue(ctx, call); !errors.Is(err, errCloseInputsMoved) {
			break
		}
	}
	var refused engineRefusal
	switch {
	case errors.As(err, &refused):
		s.answerRefusedClose(w, r, key, requestID, req.kind, refused.reason, checks)
		return
	case err != nil:
		s.writeHandlerError(w, r, err)
		return
	case !written.wrote:
		writeError(w, r, apicode.IssueClosed, "the issue is closed")
		return
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	loseEngineAnswer(req.kind)
	WriteJSON(w, http.StatusOK, engineevent.EngineRequestAnswer{
		RequestID: requestID, RequestKind: req.kind, Answer: "committed", Result: encoded,
		CurrentRevision: int64(written.issue.LastSeq), RecordRevision: basis.recordRevision,
	})
}

func (s *server) answerRefusedClose(w http.ResponseWriter, r *http.Request, key, requestID, kind, reason string, checks closeChecks) {
	ctx := r.Context()
	tx, err := s.begin(ctx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	if err := store.LockOwner(ctx, tx, store.IssueOwner(key)); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var published []model.Event
	if reason == refusedCloseBasisUnmet {
		issue, err := workrecord.ReadIssue(ctx, tx, key)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		basis, err := s.engineCloseBasis(ctx, tx, issue, checks)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if published, err = s.persistCloseBasis(ctx, tx, issue, basis); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	answer, err := engineAnswerOf(ctx, tx, key, requestID, kind, reason, nil)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := bindRequestKeyRecovery(ctx, tx, engineAnswerRecovery{Answer: answer}); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.publish(ctx, published...)
	WriteJSON(w, http.StatusOK, answer)
}

func queueEngineAnswerRecovery(ctx context.Context, b *store.WriteBatch, key string, answer engineevent.EngineRequestAnswer) error {
	claim, keyed := ctx.Value(requestKeyClaimKey{}).(requestKeyClaim)
	if !keyed {
		return nil
	}
	encoded, err := json.Marshal(answer)
	if err != nil {
		return fmt.Errorf("encode an engine answer: %w", err)
	}
	b.Queue("store the engine answer", `
		update request_keys set recovery = jsonb_build_object('engine_answer', $4::jsonb || (
			select jsonb_build_object('current_revision', i.last_seq, 'record_revision', coalesce(w.record_revision, 0))
			from issues i left join work_records w on w.issue_key = i.key where i.key = $5))
		where login = $1 and idempotency_key = $2 and attempt = $3 and status is null and recovery is null
	`, claim.login, claim.key, claim.attempt, encoded, key)
	return nil
}
