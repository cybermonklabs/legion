package events

import (
	"encoding/json"
	"fmt"

	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// EngineWorkEvent takes an allowlist of daemon fields; an architect's new payload fields cannot
// reach the daemon unless they are added to the engine contract here as well.
func EngineWorkEvent(row model.Event, runEpoch int64, mode string, modeEpoch int64) (model.Event, error) {
	var fields []string
	architectOnly := false
	switch row.Type {
	case engineevent.EngineEventWorkSessionRequested:
		fields = []string{"request_id", "role", "runtime_handle", "agent_key", "record_revision", "authority_epoch"}
	case engineevent.EngineEventWorkObligationOpened:
		fields = []string{"obligation_id", "owed_since", "deadline"}
	case engineevent.EngineEventWorkObligationDecided:
		fields = []string{"obligation_id", "decision_id"}
	case engineevent.EngineEventWorkReportRecorded:
		fields = []string{"obligation_id", "request_id", "session_attempt", "outcome", "work_round", "late"}
	case engineevent.EngineEventIssueCloseBasis:
		fields = []string{"holds", "basis_revision", "verification_version"}
	case engineevent.EngineEventWorkRoundOutcome:
		fields = []string{"work_round", "outcome", "obligation_id"}
	case engineevent.EngineEventWorkCIFailure:
		fields = []string{"work_round", "task_id", "obligation_id"}
	case engineevent.EngineEventPullRequestIndependentPassChanged:
		fields = []string{"repo", "number", "task_id", "head", "state"}
	case engineevent.EngineEventEvidenceStandingChanged:
		fields = []string{"evidence_id", "standing"}
	case engineevent.EngineEventReviewReadyChanged:
		fields = []string{"round_id", "state"}
	case engineevent.EngineEventRequestAnswered:
		answer, ok := row.Payload.(engineevent.EngineRequestAnswerPayload)
		if !ok {
			return row, fmt.Errorf("request.answered needs an engine request answer")
		}
		switch answer.RequestKind {
		case "architect_authority", "admission_grant", "obligation", "session_fact", "close_request", "mode_disposition", "mode_drained":
		case "work_decision":
			architectOnly = answer.Reason != nil && *answer.Reason == "close_basis_unmet"
		default:
			architectOnly = true
		}
		fields = []string{"request_id", "request_kind", "answer", "reason", "current_revision", "result"}
	case engineevent.EngineEventPullRequestFinalized, engineevent.EngineEventSessionFactRecorded:
	default:
		return row, nil
	}
	ordinary, err := json.Marshal(row.Payload)
	if err != nil {
		return row, err
	}
	var values map[string]json.RawMessage
	if err := json.Unmarshal(ordinary, &values); err != nil {
		return row, err
	}
	if nested := values["payload"]; nested != nil {
		values = nil
		if err := json.Unmarshal(nested, &values); err != nil {
			return row, err
		}
		ordinary = nested
	}
	if architectOnly {
		row.Payload = struct {
			ArchitectOnly bool            `json:"_engine_architect_only"`
			RunEpoch      int64           `json:"run_epoch"`
			Mode          string          `json:"mode"`
			ModeEpoch     int64           `json:"mode_epoch"`
			Payload       json.RawMessage `json:"payload"`
		}{true, runEpoch, mode, modeEpoch, ordinary}
		return row, nil
	}
	filtered := make(map[string]json.RawMessage, len(fields))
	for _, field := range fields {
		value, ok := values[field]
		if !ok {
			return row, fmt.Errorf("engine event %s lacks %s", row.Type, field)
		}
		filtered[field] = value
	}
	row.Engine = struct {
		RunEpoch  int64                      `json:"run_epoch"`
		Mode      string                     `json:"mode"`
		ModeEpoch int64                      `json:"mode_epoch"`
		Payload   map[string]json.RawMessage `json:"payload"`
	}{runEpoch, mode, modeEpoch, filtered}
	row.Payload = struct {
		Payload json.RawMessage `json:"payload"`
	}{ordinary}
	return row, nil
}
