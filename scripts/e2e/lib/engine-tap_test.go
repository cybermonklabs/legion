package main

import (
	"bytes"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
)

const (
	reportSubject = "notifications.dispatch.engine.DEMO.DEMO-1.work.report_recorded"
	issueSubject  = "notifications.dispatch.issue.DEMO.DEMO-1.work.report_recorded"
)

func TestTapChecksEngineReport(t *testing.T) {
	valid := engineFixture(t, "work.report_recorded.engine")
	withExtra := bytes.Replace(valid, []byte(`"late":`), []byte(`"z_extra":true,"evidence":{"link":"https://example.test/proof"},"late":`), 1)
	for _, tc := range []struct {
		name, subject string
		body          []byte
		wantError     string
		wantKeys      []string
	}{
		{
			name: "valid engine report", subject: reportSubject, body: valid,
			wantKeys: []string{"late", "obligation_id", "outcome", "request_id", "session_attempt", "work_round"},
		},
		{
			name: "first extra key precedes owner checks", subject: "notifications.dispatch.engine.X.X-1.work.report_recorded", body: withExtra,
			wantError: "/payload/evidence", wantKeys: []string{"evidence", "late", "obligation_id", "outcome", "request_id", "session_attempt", "work_round", "z_extra"},
		},
		{
			name: "the issue subject retains architect fields", subject: issueSubject, body: withExtra,
			wantKeys: []string{"evidence", "late", "obligation_id", "outcome", "request_id", "session_attempt", "work_round", "z_extra"},
		},
		{
			name: "invalid date-time", subject: reportSubject,
			body: bytes.Replace(valid, []byte(`2026-01-01T00:00:00Z`), []byte(`yesterday`), 1), wantError: "committed_at",
			wantKeys: []string{"late", "obligation_id", "outcome", "request_id", "session_attempt", "work_round"},
		},
		{
			name: "valid body on a different event subject", subject: "notifications.dispatch.engine.DEMO.DEMO-1.issue.labels_changed",
			body: valid, wantError: "issue.labels_changed.engine",
			wantKeys: []string{"late", "obligation_id", "outcome", "request_id", "session_attempt", "work_round"},
		},
		{
			name: "valid body on another issue", subject: "notifications.dispatch.engine.DEMO.DEMO-2.work.report_recorded",
			body: valid, wantError: "issue_key",
			wantKeys: []string{"late", "obligation_id", "outcome", "request_id", "session_attempt", "work_round"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := tapRow(t, tc.subject, tc.body, tc.wantError)
			if row.EventID != "dispatch-1" || row.EventSeq.String() != "1" || row.Type != "work.report_recorded" || !slices.Equal(row.PayloadKeys, tc.wantKeys) {
				t.Fatalf("recorded %+v, want dispatch-1, sequence 1, work.report_recorded, keys %v", row, tc.wantKeys)
			}
		})
	}
}

func TestTapNamesExtraFieldInTheMatchingRequestAnswer(t *testing.T) {
	const subject = "notifications.dispatch.engine.DEMO.DEMO-1.request.answered"
	valid := engineFixture(t, "request.answered.engine")
	tapRow(t, subject, valid, "")
	invalid := bytes.Replace(valid, []byte(`"authority_epoch": 2`), []byte(`"authority_epoch": 2, "extra": true`), 1)
	tapRow(t, subject, invalid, "/payload/result/extra")
}

func TestTapChecksWrappedEngineReports(t *testing.T) {
	valid := engineFixture(t, "work.report_recorded.engine")
	invalid := bytes.Replace(valid, []byte(`"late":`), []byte(`"evidence":{},"late":`), 1)
	for _, tc := range []struct {
		name      string
		payload   any
		summary   *string
		wantError string
	}{
		{name: "Envoy string payload", payload: string(valid)},
		{name: "Envoy object payload with an empty summary", payload: json.RawMessage(valid), summary: new(string)},
		{name: "invalid event inside Envoy payload", payload: string(invalid), wantError: "/payload/evidence"},
		{name: "nonempty summary on the wrapper", payload: string(valid), summary: new("synthetic answer text"), wantError: "/payload_summary"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wrapper := map[string]any{
				"event_id": "transport-1", "source": "dispatch", "topic": reportSubject, "payload": tc.payload,
			}
			keys := []string{"event_id", "payload", "source", "topic"}
			if tc.summary != nil {
				wrapper["payload_summary"] = *tc.summary
				keys = []string{"event_id", "payload", "payload_summary", "source", "topic"}
			}
			wire, err := json.Marshal(wrapper)
			if err != nil {
				t.Fatal(err)
			}
			row := tapRow(t, reportSubject, wire, tc.wantError)
			if row.EventID != "dispatch-1" || row.EventSeq.String() != "1" || row.Type != "work.report_recorded" {
				t.Fatalf("recorded %+v, want the inner event's metadata", row)
			}
			if !slices.Equal(row.EnvelopeKeys, keys) {
				t.Fatalf("recorded wrapper keys %v, want %v", row.EnvelopeKeys, keys)
			}
		})
	}
}

func TestTapRejectsShortEngineEnvelope(t *testing.T) {
	wire, err := json.Marshal(map[string]any{
		"id": "transport-1", "payload": json.RawMessage(engineFixture(t, "work.report_recorded.engine")),
	})
	if err != nil {
		t.Fatal(err)
	}
	tapRow(t, reportSubject, wire, "/id")
}

func TestTapRecordsLegacyDispatchEnvelope(t *testing.T) {
	const subject = "notifications.dispatch.issue.DEMO.DEMO-1.issue.updated"
	wire, err := json.Marshal(map[string]any{
		"event_id": "dispatch-17", "source": "dispatch", "topic": subject,
		"payload": `{"id":17,"seq":9007199254740993,"type":"issue.updated","payload":{"title":"Keep the exact payload","status":"todo"}}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	row := tapRow(t, subject, wire, "")
	if row.EventID != "dispatch-17" || row.EventSeq.String() != "9007199254740993" || row.Type != "issue.updated" ||
		!slices.Equal(row.PayloadKeys, []string{"status", "title"}) || string(row.Payload) != `{"status":"todo","title":"Keep the exact payload"}` {
		t.Fatalf("recorded %+v with payload %s, want the legacy event's metadata and payload", row, row.Payload)
	}
}

type observedTapRow struct {
	Subject      string          `json:"subject"`
	EventID      string          `json:"event_id"`
	EventSeq     json.Number     `json:"event_seq"`
	Type         string          `json:"type"`
	PayloadKeys  []string        `json:"payload_keys"`
	EnvelopeKeys []string        `json:"envelope_keys"`
	Payload      json.RawMessage `json:"payload"`
}

func tapRow(t *testing.T, subject string, wire []byte, wantError string) observedTapRow {
	t.Helper()
	schemas, err := loadEngineSchemas("../../../packages/contracts/schemas/engine-events.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	err = recordMessage(json.NewEncoder(&out), schemas, subject, wire)
	if wantError == "" && err != nil {
		t.Fatal(err)
	}
	if wantError != "" && (err == nil || !strings.Contains(err.Error(), subject) || !strings.Contains(err.Error(), wantError)) {
		t.Fatalf("recordMessage: got %v, want %s and %s", err, subject, wantError)
	}
	var row observedTapRow
	if err := json.Unmarshal(out.Bytes(), &row); err != nil || row.Subject != subject || !bytes.HasSuffix(out.Bytes(), []byte{'\n'}) {
		t.Fatalf("recordMessage: expected one JSONL row for %s, got %q (%v)", subject, out.Bytes(), err)
	}
	return row
}

func engineFixture(t *testing.T, definition string) []byte {
	t.Helper()
	raw, err := os.ReadFile("../../../packages/contracts/fixtures/engine-events/events.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixtures map[string][]json.RawMessage
	if err := json.Unmarshal(raw, &fixtures); err != nil {
		t.Fatal(err)
	}
	if len(fixtures[definition]) == 0 {
		t.Fatalf("missing fixture for %s", definition)
	}
	return fixtures[definition][0]
}
