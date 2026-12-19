package listenerwire_test

import (
	"encoding/json"
	"flag"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/releaserecordtest"
	"github.com/sjawhar/envoy/listenerwire"
)

var updateReleaseRecords = flag.Bool("update", false, "rewrite testdata/release-records/head/envelope.json from what the head writes")

// envelopeRecord is the record name of an envelope as ENVOY_NOTIFICATIONS stores it, and
// envelopeCases the cases each build writes of it: an agent message in the old form, the project
// form and the no-project form of its topic, an envelope of the required fields alone, one that
// wants no reply (the JSON literal false), and one that carries a field of a later release.
const envelopeRecord = "envelope"

var envelopeCases = []string{"agent-old-form", "agent-project-form", "agent-no-project-form", "required-only", "expects-no-reply", "unknown-field"}

// readEnvelope is how a reader of the stream takes an envelope: decoded, then held to the schema
// (Validate), with the forms of its topic the reader filters and matches it by (TopicForms).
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

// headEnvelopes are the head's envelopes, every field of the schema set in each agent message.
func headEnvelopes(t *testing.T) []releaserecordtest.HeadCase {
	t.Helper()
	expiresAt, keptAt := int64(1796845900000), int64(1796845500000)
	agent := func(topic string) listenerwire.Envelope {
		return listenerwire.Envelope{
			EventID:           "evt-head-agent",
			Source:            "agent",
			SourceEventID:     "src-head-agent",
			SourceSession:     "ses-head-sender",
			Topic:             topic,
			DedupeKey:         "dedupe-head-agent",
			IssuedAt:          1796845400000,
			ExpiresAt:         &expiresAt,
			KeptAt:            &keptAt,
			MentionDedupeKeys: map[string]string{"ses-head-mentioned": "dedupe-head-mention"},
			Role:              "lead-reviewer",
			PayloadSummary:    "the head's agent message",
			PayloadRef:        "ref-head",
			Payload:           `{"text":"from the head"}`,
			TraceID:           "trace-head",
			Sender:            &listenerwire.EnvelopeSender{SessionID: "ses-head-sender", Machine: "machine-head", Cwd: "/work/head", Title: "the head's sender", Roles: []string{"lead-reviewer"}},
			InReplyTo:         "evt-head-earlier",
			Supersedes:        "evt-head-superseded",
			Urgency:           "high",
			ExpectsReply:      listenerwire.ExpectsReplyRequired,
		}
	}
	requiredOnly := listenerwire.Envelope{
		EventID:        "evt-head-dispatch",
		Source:         "dispatch",
		SourceEventID:  "src-head-dispatch",
		Topic:          contracts.DispatchIssueSubject("INFRA", "INFRA-1", "comment.created"),
		DedupeKey:      "dedupe-head-dispatch",
		IssuedAt:       1796845400000,
		PayloadSummary: "the head's issue event",
		TraceID:        "trace-head-dispatch",
	}
	noReply := requiredOnly
	noReply.Source = "agent"
	noReply.Topic = contracts.AgentSubject("INFRA", "ses-head-recipient")
	noReply.ExpectsReply = listenerwire.ExpectsReplyNone
	values := []listenerwire.Envelope{
		agent(contracts.LegacyAgentSubject("ses-head-recipient")),
		agent(contracts.AgentSubject("INFRA", "ses-head-recipient")),
		agent(contracts.AgentSubject(contracts.NoProject, "ses-head-recipient")),
		requiredOnly,
		noReply,
		agent(contracts.AgentSubject("INFRA", "ses-head-recipient")),
	}
	cases := make([]releaserecordtest.HeadCase, 0, len(values))
	for i, value := range values {
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatalf("encode the head's %s: %v", envelopeCases[i], err)
		}
		if envelopeCases[i] == "unknown-field" {
			if data, err = releaserecordtest.WithUnknownField(data); err != nil {
				t.Fatal(err)
			}
		}
		cases = append(cases, releaserecordtest.HeadCase{Name: envelopeCases[i], Bytes: data, Value: value})
	}
	return cases
}

// The head reads each envelope a deployed release wrote, in every form of an agent topic, field by
// field as the release encoded it, takes the forms of its topic the release takes, and takes a
// field it does not know. Each release's cases set every field its envelope type declares.
func TestTheHeadReadsTheDeployedReleasesEnvelopes(t *testing.T) {
	t.Parallel()
	for _, tag := range releaserecordtest.Tags(t) {
		releaserecordtest.RequireFieldCoverage(t, tag, envelopeRecord)
		releaserecordtest.RequireHeadReads(t, tag, envelopeRecord, envelopeCases, readEnvelope)
	}
}

// Each deployed release read the head's envelopes, as they are written now, field by field, took
// the forms of each topic the head takes, and took a field it does not know. The head's cases set
// every field its envelope type declares.
func TestTheDeployedReleaseReadsTheHeadsEnvelopes(t *testing.T) {
	t.Parallel()
	cases := headEnvelopes(t)
	releaserecordtest.RequireHead(t, envelopeRecord, "go test ./listenerwire -run '^TestTheDeployedReleaseReadsTheHeadsEnvelopes$' -update", cases, readEnvelope, *updateReleaseRecords)
	releaserecordtest.RequireFieldCoverage(t, releaserecordtest.HeadDir, envelopeRecord)
	for _, tag := range releaserecordtest.Tags(t) {
		releaserecordtest.RequireReleaseReads(t, tag, envelopeRecord, cases, readEnvelope)
	}
}
