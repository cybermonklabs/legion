package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type sessionFactHook func(*server, context.Context, pgx.Tx, engineIssue, engineevent.EngineSessionFactRequest) error

var sessionFactHooks = []sessionFactHook{(*server).resolveHeldWorkReport}

const newestSessionReservation = `f.recorded_at desc, f.fact_id desc`

func (s *server) postSessionFact(w http.ResponseWriter, r *http.Request) {
	in := v2Body[engineevent.EngineSessionFactRequest](r)
	var experiment *engineevent.EngineAdmissionExperiment
	if len(in.Experiment) != 0 {
		if err := json.Unmarshal(in.Experiment, &experiment); err != nil {
			writeError(w, r, apicode.InvalidJSON, "Invalid experiment assignment.")
			return
		}
	}
	if !validWorkUUID(in.RequestID) || !validWorkUUID(in.SessionAttempt) ||
		(in.RequestIDOfSession != nil && !validWorkUUID(*in.RequestIDOfSession)) ||
		(in.State == "starting" && in.Cause == "keyed_session_lost" && in.RequestIDOfSession == nil) ||
		in.Role == "" || !validWorkSessionState(in.State) || !validAdmissionExperiment(experiment) ||
		experiment != nil && (in.Role != "architect" || in.State != "starting" && in.State != "running") {
		writeError(w, r, apicode.InvalidJSON, "Name a request, an attempt, a role and a session state.")
		return
	}
	req := engineRequest{ID: in.RequestID, Kind: "session_fact", RunEpoch: in.RunEpoch, ModeEpoch: in.ModeEpoch, ExpectedRevision: in.ExpectedRevision, PublishEngineAnswer: true}
	req.LocksWorkTree = experiment != nil
	if !s.requireWorkFactDaemon(w, r, req) {
		return
	}
	s.commitEngineRequest(w, r, r.PathValue("key"), req, nil, func(ctx context.Context, tx pgx.Tx, issue engineIssue, actor model.Actor) (engineevent.EngineHTTPAnswer, error) {
		return s.recordSessionFact(ctx, tx, issue, actor, in, experiment)
	})
}

func (s *server) requireWorkFactDaemon(w http.ResponseWriter, r *http.Request, req engineRequest) bool {
	caller, resolved := s.brokerCredentialActor(r)
	key := r.PathValue("key")
	if !resolved || caller.Project == nil || *caller.Project != legionProjectOf(key) ||
		!provesIssueDaemon(caller.Credential, key) || caller.Credential.ReadOnly || caller.Credential.Delegated {
		WriteJSON(w, http.StatusForbidden, engineRequesterRefusal(req, engineIssue{}, "writer_not_permitted"))
		return false
	}
	return true
}

func validWorkUUID(value string) bool {
	id, err := uuid.Parse(value)
	return err == nil && id.String() == value
}

func validWorkSessionState(state string) bool {
	switch state {
	case "starting", "running", "waiting", "failed", "ended", "exhausted":
		return true
	default:
		return false
	}
}

func (s *server) recordSessionFact(ctx context.Context, tx pgx.Tx, issue engineIssue, actor model.Actor, in engineevent.EngineSessionFactRequest, experiment *engineevent.EngineAdmissionExperiment) (engineevent.EngineHTTPAnswer, error) {
	if experiment != nil {
		var eligible bool
		if err := tx.QueryRow(ctx, `select i.status in ('in_progress','testing','needs_review') and coalesce(e.eligible,false)
			from issues i left join issue_eligibility e on e.issue_key=i.key where i.key=$1`, issue.Key).Scan(&eligible); err != nil {
			return engineevent.EngineHTTPAnswer{}, err
		}
		if !eligible {
			return engineAnswerRefused("not_eligible"), nil
		}
		if err := saveAdmissionExperiment(ctx, tx, issue.Key, experiment); err != nil {
			return engineevent.EngineHTTPAnswer{}, err
		}
	}
	var now time.Time
	if err := tx.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
		return engineevent.EngineHTTPAnswer{}, err
	}
	fact := engineevent.EngineWorkSessionFact{
		FactID: in.RequestID, SessionAttempt: in.SessionAttempt, RequestID: in.RequestIDOfSession,
		Role: in.Role, State: in.State, Cause: in.Cause, SessionID: in.SessionID, RecordedAt: now.UTC().Format(time.RFC3339Nano),
	}
	bound := false
	if in.State == "running" && in.RequestIDOfSession != nil && in.SessionID != nil && *in.SessionID != "" {
		var err error
		bound, err = bindRunningWorkAttempt(ctx, tx, issue, in)
		if err != nil {
			return engineevent.EngineHTTPAnswer{}, err
		}
	}
	if _, err := tx.Exec(ctx, `
		insert into issue_session_facts (issue_key, fact_id, recorded_at, run_epoch, agent_key, proves_running, payload)
		values ($1, $2::text::uuid, $3, $4, $5, $6, $7::jsonb)
	`, issue.Key, fact.FactID, now, issue.RunEpoch, in.AgentKey, bound, fact); err != nil {
		return engineevent.EngineHTTPAnswer{}, err
	}
	recorded := engineevent.SessionFactRecordedArchitect{RunEpoch: issue.RunEpoch, Mode: issue.Mode, ModeEpoch: issue.ModeEpoch}
	recorded.Payload.SessionAttempt = fact.SessionAttempt
	recorded.Payload.RequestID = fact.RequestID
	recorded.Payload.Role = fact.Role
	recorded.Payload.State = fact.State
	recorded.Payload.Cause = fact.Cause
	keyedSessionLost := in.State == "starting" && in.Cause == "keyed_session_lost"
	if in.RequestIDOfSession != nil {
		var agentKey, taskID *string
		err := tx.QueryRow(ctx, `select r.agent_key,r.task_id,r.task_issue_key
			from work_session_requests r where r.issue_key=$1 and r.request_id=$2::text::uuid`,
			issue.Key, *in.RequestIDOfSession).Scan(&agentKey, &taskID, &recorded.Payload.TaskIssueKey)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return engineevent.EngineHTTPAnswer{}, err
		}
		if keyedSessionLost {
			recorded.Payload.AgentKey, recorded.Payload.TaskID = agentKey, taskID
		}
	}
	var projected any
	if !keyedSessionLost {
		receipt := engineevent.SessionFactRecordedEngine{RunEpoch: issue.RunEpoch, Mode: issue.Mode, ModeEpoch: issue.ModeEpoch}
		receipt.Payload.RequestID, receipt.Payload.State = fact.RequestID, fact.State
		projected = receipt
	}
	if err := s.appendEngineWorkEvent(ctx, tx, issue, actor, engineevent.EngineEventSessionFactRecorded, recorded, projected); err != nil {
		return engineevent.EngineHTTPAnswer{}, err
	}
	if bound {
		for _, hook := range sessionFactHooks {
			if err := hook(s, ctx, tx, issue, in); err != nil {
				return engineevent.EngineHTTPAnswer{}, err
			}
		}
	}
	return committedWorkFactAnswer(engineevent.EngineRequestSessionFactResult{FactID: fact.FactID})
}

func bindRunningWorkAttempt(ctx context.Context, tx pgx.Tx, issue engineIssue, in engineevent.EngineSessionFactRequest) (bool, error) {
	updated, err := tx.Exec(ctx, `
		update work_session_requests r
		set current_attempt = $3::text::uuid, session_id = $4,
		    agent_key = case when r.current_attempt = $3::text::uuid then coalesce(r.agent_key, $5) else $5 end
		where r.issue_key = $1 and r.request_id = $2::text::uuid and r.role = $6
		  and r.run_epoch = $7 and r.mode_epoch = $8 and r.state = 'wanted'
		  and coalesce((
		      select f.payload->>'session_id' from issue_session_facts f
		      where f.issue_key = $1 and f.run_epoch = $7
		        and f.payload->>'request_id' = $2 and f.payload->>'session_attempt' = $3
		        and f.payload->>'role' = $6 and f.payload->>'state' = 'starting'
		        and nullif(f.payload->>'session_id', '') is not null
		      order by `+newestSessionReservation+`
		      limit 1
		  ), case when r.post_plan_role is null then $4::text end) = $4
		  and ((r.current_attempt = $3::text::uuid and r.session_id = $4) or
		       ((r.current_attempt is null or r.current_attempt <> $3::text::uuid) and not exists (
		           select 1 from issue_session_facts f
		           where f.issue_key = $1 and f.run_epoch = $7 and f.proves_running
		             and f.payload->>'request_id' = $2 and f.payload->>'session_attempt' = $3
		       )))
	`, issue.Key, *in.RequestIDOfSession, in.SessionAttempt, *in.SessionID, in.AgentKey, in.Role, issue.RunEpoch, issue.ModeEpoch)
	return updated.RowsAffected() != 0, err
}

func committedWorkFactAnswer(result any) (engineevent.EngineHTTPAnswer, error) {
	body, err := json.Marshal(result)
	return engineevent.EngineHTTPAnswer{Answer: "committed", Result: body}, err
}

func readWorkRecordSessionFacts(ctx context.Context, q queryer, key string) ([]engineevent.EngineWorkSessionFact, error) {
	rows, err := q.Query(ctx, `
		select payload from issue_session_facts where issue_key = $1 order by recorded_at, fact_id
	`, key)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[engineevent.EngineWorkSessionFact])
}
