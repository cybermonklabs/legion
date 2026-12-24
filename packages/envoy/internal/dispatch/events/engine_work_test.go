package events

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestWorkFactsDoNotWakeIssueFollowers(t *testing.T) {
	t.Parallel()
	broker := NewBroker()
	for _, kind := range []string{
		"pull_request.finalized", "request.answered", "work.obligation_opened",
		"work.obligation_cancelled", "work.obligation_decided", "work.session_requested", "work.task_terminal",
		"work.report_recorded", "session.fact_recorded", "issue.close_basis",
	} {
		event := model.Event{Type: kind, Actor: model.Actor{Kind: "user", ID: "alice"}}
		if !Quiet(event) || broker.Notify(event) {
			t.Errorf("%s: quiet = %t, notify = %t", kind, Quiet(event), broker.Notify(event))
		}
	}
	for _, kind := range []string{"issue.pull_request_closed", "work.round_outcome"} {
		event := model.Event{Type: kind, Actor: model.Actor{Kind: "user", ID: "alice"}}
		if Quiet(event) || !broker.Notify(event) {
			t.Errorf("%s: quiet = %t, notify = %t", kind, Quiet(event), broker.Notify(event))
		}
	}
}

func TestWorkEventIdentityDoesNotSpendEngineSequenceOnArchitectOnly(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedEventOwners(t, database)
	broker := NewBroker()
	actor := model.Actor{Kind: "user", ID: "alice"}
	type identity struct {
		ID          string `json:"event_id"`
		Seq         int64  `json:"event_seq"`
		Type        string `json:"type"`
		Issue       string `json:"issue_key"`
		Project     string `json:"project"`
		Revision    int64  `json:"revision"`
		RunEpoch    int64  `json:"run_epoch"`
		Mode        string `json:"mode"`
		ModeEpoch   int64  `json:"mode_epoch"`
		CommittedAt string `json:"committed_at"`
	}
	type projection struct {
		identity
		Payload map[string]any `json:"payload"`
	}
	for _, tc := range []struct {
		kind   string
		issue  string
		seq    int64
		engine bool
	}{
		{"work.obligation_opened", "PP-1", 1, true},
		{"work.task_terminal", "PP-1", 2, false},
		{"work.obligation_opened", "PP-2", 2, true},
	} {
		const obligationID = "1e7d2c7d-2814-4312-8fab-994d7eb6775c"
		const openedAt = "2026-09-09T00:00:00Z"
		const deadline = "2026-09-09T00:15:00Z"
		architect := projection{
			identity: identity{RunEpoch: 3, Mode: "a2", ModeEpoch: 5},
			Payload: map[string]any{"task_id": "compile", "outcome": "done", "reason": "verified",
				"decision_id": obligationID, "record_revision": 4},
		}
		var engine any
		if tc.engine {
			architect.Payload = map[string]any{
				"obligation_id": obligationID, "owed_since": openedAt, "deadline": deadline,
				"kind": "report", "source_kind": "report", "source_id": obligationID, "subject_issue": nil,
			}
			engine = projection{
				identity: architect.identity,
				Payload:  map[string]any{"obligation_id": obligationID, "owed_since": openedAt, "deadline": deadline},
			}
		}
		event := EngineWorkEvent(model.Event{
			Type: tc.kind, IssueKey: &tc.issue, Actor: actor,
		}, architect, engine)
		row := appendEvent(t, database, broker, event)
		var ordinary, daemon json.RawMessage
		var engineSeq *int64
		if err := database.Pool.QueryRow(t.Context(), `
			select e.payload, p.payload, p.event_seq
			from events e left join engine_events p on p.owner_event_id = e.id where e.id = $1
		`, row.ID).Scan(&ordinary, &daemon, &engineSeq); err != nil {
			t.Fatal(err)
		}
		var owner projection
		if err := json.Unmarshal(ordinary, &owner); err != nil {
			t.Fatal(err)
		}
		stamp, err := time.Parse(time.RFC3339Nano, owner.CommittedAt)
		want := identity{fmt.Sprintf("dispatch-%d", row.ID), tc.seq, tc.kind, tc.issue, "PP",
			int64(row.Seq), 3, "a2", 5, owner.CommittedAt}
		if err != nil || stamp.IsZero() || owner.identity != want {
			t.Fatalf("%s on %s: architect identity = %+v, want %+v (timestamp: %v)", tc.kind, tc.issue, owner.identity, want, err)
		}
		if !tc.engine {
			if engineSeq != nil || daemon != nil || owner.Payload["task_id"] != "compile" {
				t.Fatalf("architect-only task: engine sequence = %v, engine payload = %s, architect payload = %s",
					engineSeq, daemon, ordinary)
			}
			continue
		}
		var daemonView projection
		if err := json.Unmarshal(daemon, &daemonView); err != nil {
			t.Fatal(err)
		}
		if engineSeq == nil || *engineSeq != tc.seq || daemonView.identity != owner.identity {
			t.Fatalf("dual projections disagree: architect = %s, engine = %s, sequence = %v", ordinary, daemon, engineSeq)
		}
		if owner.Payload["source_id"] != obligationID ||
			len(daemonView.Payload) != 3 || daemonView.Payload["obligation_id"] != obligationID ||
			daemonView.Payload["owed_since"] != openedAt ||
			daemonView.Payload["deadline"] != deadline {
			t.Fatalf("obligation payload views: architect = %s, engine = %s", ordinary, daemon)
		}
	}
}
