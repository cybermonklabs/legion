// The capture program of a legion-envoy release's retained shared records. capture-release-records.sh
// copies this tree over the release's Envoy module, with the head's internal/releaserecordtest, and
// builds and runs it there, so each record is written and read with the release's own types: the
// envelope here, the expiry notice and the stream configuration in internal/bus, and the CI records
// in internal/cistore (each package's release_records_capture.go). Each record's cases carry the
// names the head's test of it reads (release_records_test.go in the record's package).
package main

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/releaserecordtest"
	"github.com/sjawhar/envoy/listenerwire"
)

func main() {
	records := []releaserecordtest.Record{{Package: "listenerwire", Name: "envelope", Write: writeEnvelopes, Read: readEnvelope}}
	records = append(records, bus.ReleaseRecords()...)
	records = append(records, cistore.ReleaseRecords()...)
	if err := releaserecordtest.Main(os.Args[1:], records); err != nil {
		fmt.Fprintln(os.Stderr, "release-records-capture:", err)
		os.Exit(1)
	}
}

// readEnvelope is how this release's readers of the stream take an envelope: decoded, then held to
// the schema (Validate), with the forms of its topic they filter and match it by (TopicForms).
func readEnvelope(_ string, data []byte) (any, map[string]any, error) {
	var envelope listenerwire.Envelope
	if err := json.Unmarshal(data, &envelope); err != nil {
		return nil, nil, err
	}
	if err := envelope.Validate(); err != nil {
		return nil, nil, err
	}
	return envelope, map[string]any{"topic_forms": contracts.TopicForms(envelope.Topic)}, nil
}

// writeEnvelopes writes this release's envelopes: an agent message, every field of the schema set,
// in the old form, the project form and the no-project form of its topic; one of the required
// fields alone; one that wants no reply; and an agent message that carries a field of a later
// release.
func writeEnvelopes() ([]releaserecordtest.WrittenCase, error) {
	expiresAt, keptAt := int64(1796845900000), int64(1796845500000)
	agent := func(topic string) listenerwire.Envelope {
		return listenerwire.Envelope{
			EventID:           "evt-release-agent",
			Source:            "agent",
			SourceEventID:     "src-release-agent",
			SourceSession:     "ses-release-sender",
			Topic:             topic,
			DedupeKey:         "dedupe-release-agent",
			IssuedAt:          1796845400000,
			ExpiresAt:         &expiresAt,
			KeptAt:            &keptAt,
			MentionDedupeKeys: map[string]string{"ses-release-mentioned": "dedupe-release-mention"},
			Role:              "lead-reviewer",
			PayloadSummary:    "the release's agent message",
			PayloadRef:        "ref-release",
			Payload:           `{"text":"from the release"}`,
			TraceID:           "trace-release",
			Sender:            &listenerwire.EnvelopeSender{SessionID: "ses-release-sender", Machine: "machine-release", Cwd: "/work/release", Title: "the release's sender", Roles: []string{"lead-reviewer"}},
			InReplyTo:         "evt-release-earlier",
			Supersedes:        "evt-release-superseded",
			Urgency:           "high",
			ExpectsReply:      listenerwire.ExpectsReplyRequired,
		}
	}
	requiredOnly := listenerwire.Envelope{
		EventID:        "evt-release-dispatch",
		Source:         "dispatch",
		SourceEventID:  "src-release-dispatch",
		Topic:          contracts.DispatchIssueSubject("INFRA", "INFRA-1", "comment.created"),
		DedupeKey:      "dedupe-release-dispatch",
		IssuedAt:       1796845400000,
		PayloadSummary: "the release's issue event",
		TraceID:        "trace-release-dispatch",
	}
	noReply := requiredOnly
	noReply.Source = "agent"
	noReply.Topic = contracts.AgentSubject("INFRA", "ses-release-recipient")
	noReply.ExpectsReply = listenerwire.ExpectsReplyNone
	cases := []struct {
		name     string
		envelope listenerwire.Envelope
	}{
		{"agent-old-form", agent(contracts.LegacyAgentSubject("ses-release-recipient"))},
		{"agent-project-form", agent(contracts.AgentSubject("INFRA", "ses-release-recipient"))},
		{"agent-no-project-form", agent(contracts.AgentSubject(contracts.NoProject, "ses-release-recipient"))},
		{"required-only", requiredOnly},
		{"expects-no-reply", noReply},
		{"unknown-field", agent(contracts.AgentSubject("INFRA", "ses-release-recipient"))},
	}
	written := make([]releaserecordtest.WrittenCase, 0, len(cases))
	for _, c := range cases {
		data, err := json.Marshal(c.envelope)
		if err != nil {
			return nil, fmt.Errorf("encode %s: %w", c.name, err)
		}
		if c.name == "unknown-field" {
			if data, err = releaserecordtest.WithUnknownField(data); err != nil {
				return nil, err
			}
		}
		writtenCase, err := releaserecordtest.NewCase(c.name, "", data, c.envelope, readEnvelope)
		if err != nil {
			return nil, err
		}
		written = append(written, writtenCase)
	}
	return written, nil
}
