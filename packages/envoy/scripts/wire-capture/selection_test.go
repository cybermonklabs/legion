//go:build wirecapture

package wirecapture

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats/wirerecord"
)

func fixtureSelections(t testing.TB) []wirerecord.StepSelection {
	t.Helper()
	fixture := readInputs(t)
	selections := make([]wirerecord.StepSelection, 0, len(fixture.Steps))
	for i, step := range fixture.Steps {
		selection := wirerecord.StepSelection{Name: fmt.Sprintf("step %02d %s", i+1, step.Kind)}
		for _, value := range []string{step.Session, step.Epoch, step.SourceSession, step.PreviousSession, step.Role, step.Delivery, step.IdempotencyKey, step.DedupeKey, step.Topic, step.Subject, step.Message, step.Bytes, step.Title, step.RefusedHeadSHA} {
			if value != "" {
				selection.Tokens = append(selection.Tokens, value)
			}
		}
		if step.Project != "" {
			selection.Tokens = append(selection.Tokens, step.Project+"-")
		}
		if len(step.Envelope) > 0 {
			var envelope struct {
				EventID string `json:"event_id"`
				TraceID string `json:"trace_id"`
				Summary string `json:"payload_summary"`
			}
			if err := json.Unmarshal(step.Envelope, &envelope); err != nil {
				t.Fatalf("decode selection envelope: %v", err)
			}
			for _, value := range []string{envelope.EventID, envelope.TraceID, envelope.Summary} {
				if value != "" {
					selection.Tokens = append(selection.Tokens, value)
				}
			}
		}
		switch step.Kind {
		case "dispatch_started":
			selection.Tokens = append(selection.Tokens, serverStartedSubject)
		case "natstail":
			selection.Programs = []string{natstailProgram}
		case "register":
			selection.ConnectionPrefixes = []string{"envoy-session-consumers "}
		case "catchup_endpoints":
			for request := range catchuptest.EndpointSubjects() {
				selection.Tokens = append(selection.Tokens, fmt.Sprintf("%032x", request+1))
			}
		}
		slices.Sort(selection.Tokens)
		selection.Tokens = slices.Compact(selection.Tokens)
		selections = append(selections, selection)
	}
	return selections
}
