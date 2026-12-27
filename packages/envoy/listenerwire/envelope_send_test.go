package listenerwire_test

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/listenerwire"
)

// TestASendPassesNoEnvelopeThatAReaderRefuses gives each bounded field its values at and past each
// bound. A sender checks a message with ValidateSend, so a value it passes and DecodeEnvelope
// refuses is a message every reader refuses for good, and the sender learns of it from a dead
// letter. Validate takes each, since the live listener drops a stored message that fails it.
func TestASendPassesNoEnvelopeThatAReaderRefuses(t *testing.T) {
	t.Parallel()
	const most = 1<<53 - 1
	epoch := func(value int64) func(*listenerwire.Envelope) {
		return func(e *listenerwire.Envelope) { e.HolderEpoch = &value }
	}
	expires := func(value int64) func(*listenerwire.Envelope) {
		return func(e *listenerwire.Envelope) { e.ExpiresAt = &value }
	}
	kept := func(value int64) func(*listenerwire.Envelope) {
		return func(e *listenerwire.Envelope) { e.KeptAt = &value }
	}
	issued := func(value int64) func(*listenerwire.Envelope) {
		return func(e *listenerwire.Envelope) { e.IssuedAt = value }
	}
	github := func(body string) func(*listenerwire.Envelope) {
		return func(e *listenerwire.Envelope) { e.GithubBody = body }
	}
	omitted := func(bytes int64) func(*listenerwire.Envelope) {
		return func(e *listenerwire.Envelope) {
			e.GithubBodyOmitted = &listenerwire.EnvelopeGithubBodyOmitted{
				BodyOmitted: "past the limit", BodyBytes: bytes, Event: "push", Delivery: "d-1", Repository: "acme/widgets",
			}
		}
	}
	for _, row := range []struct {
		name  string
		set   func(*listenerwire.Envelope)
		valid bool
	}{
		{"issued_at at its least", issued(-most), true},
		{"issued_at below it", issued(-most - 1), false},
		{"issued_at at its most", issued(most), true},
		{"issued_at past it", issued(most + 1), false},
		{"expires_at at its most", expires(most), true},
		{"expires_at past it", expires(most + 1), false},
		{"kept_at at its least", kept(-most), true},
		{"kept_at below it", kept(-most - 1), false},
		{"holder_epoch 1", epoch(1), true},
		{"holder_epoch 0", epoch(0), false},
		{"holder_epoch -1", epoch(-1), false},
		{"holder_epoch past its most", epoch(most + 1), false},
		{"a github_body of two characters", github("{}"), true},
		{"a github_body of one", github("1"), false},
		{"a github_body of one character of four bytes", github("\U0001F600"), false},
		{"body_bytes 1", omitted(1), true},
		{"body_bytes -1", omitted(-1), false},
		{"body_bytes past its most", omitted(most + 1), false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			env := listenerwire.Envelope{
				EventID: "event", Source: "agent", SourceEventID: "source", Topic: "notifications.agent.INFRA.ses_b",
				DedupeKey: "dedupe", IssuedAt: 1, PayloadSummary: "message", TraceID: "trace",
			}
			row.set(&env)
			body, err := json.Marshal(env)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := listenerwire.DecodeEnvelope(body); (err == nil) != row.valid {
				t.Errorf("DecodeEnvelope(%s) = %v, want taken %v", body, err, row.valid)
			}
			if err := env.ValidateSend(); (err == nil) != row.valid {
				t.Errorf("ValidateSend() = %v, want valid %v", err, row.valid)
			}
			if err := env.Validate(); err != nil {
				t.Errorf("Validate() = %v, want the stored message taken", err)
			}
		})
	}
	t.Run("a new message with no topic", func(t *testing.T) {
		t.Parallel()
		if err := (listenerwire.Envelope{
			EventID: "event", Source: "agent", SourceEventID: "source", DedupeKey: "dedupe", IssuedAt: 1, PayloadSummary: "message", TraceID: "trace",
		}).ValidateSend(); err == nil {
			t.Error("ValidateSend() = nil, want each refusal of Validate")
		}
	})
}
