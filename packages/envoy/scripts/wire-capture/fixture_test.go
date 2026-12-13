// Package wirecapture is the real-stack wire capture of the jetstream-api kept check: TestWireCapture
// (capture_test.go, build tag wirecapture) runs the programs of two commits on the fixture
// inputs.json and compares their wire and their store, and scripts/wire-capture.sh builds the
// programs and runs it. This file holds the fixture's form, which an untagged test holds the
// fixture to.
package wirecapture

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"maps"
	"regexp"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/testnats/wirerecord"
)

// inputsJSON is the fixture, and deltasJSON the differences between the two commits a capture
// compares that the change between them is meant to make (wirerecord.Deltas).
var (
	//go:embed inputs.json
	inputsJSON []byte
	//go:embed deltas.json
	deltasJSON []byte
)

// inputs is the fixture: the fixed identities every program runs with, and the steps the capture
// takes in order, each with the fixed ids and times its kind needs.
type inputs struct {
	MachineID     string        `json:"machine_id"`
	WebhookSecret string        `json:"webhook_secret"`
	DispatchToken string        `json:"dispatch_token"`
	DispatchLogin string        `json:"dispatch_login"`
	Catchup       catchupInputs `json:"catchup"`
	Steps         []step        `json:"steps"`
}

// catchupInputs are the identities the catch-up service's endpoints are asked as: a session and
// its context for the session verbs, a Legion project token for the daemon's read, and the
// operator's name for the replay.
type catchupInputs struct {
	Session     string `json:"session"`
	Context     string `json:"context"`
	DaemonToken string `json:"daemon_token"`
	Operator    string `json:"operator"`
}

// step is one step of the fixture: its kind (stepKinds), a name that says what it is, and the
// fields its kind requires.
type step struct {
	Kind            string          `json:"kind"`
	Name            string          `json:"name"`
	Session         string          `json:"session,omitempty"`
	Epoch           string          `json:"epoch,omitempty"`
	SourceSession   string          `json:"source_session,omitempty"`
	PreviousSession string          `json:"previous_session,omitempty"`
	Role            string          `json:"role,omitempty"`
	Event           string          `json:"event,omitempty"`
	Fixture         string          `json:"fixture,omitempty"`
	Delivery        string          `json:"delivery,omitempty"`
	IdempotencyKey  string          `json:"idempotency_key,omitempty"`
	DedupeKey       string          `json:"dedupe_key,omitempty"`
	Topic           string          `json:"topic,omitempty"`
	Subject         string          `json:"subject,omitempty"`
	Message         string          `json:"message,omitempty"`
	Envelope        json.RawMessage `json:"envelope,omitempty"`
	Bytes           string          `json:"bytes,omitempty"`
	Project         string          `json:"project,omitempty"`
	Title           string          `json:"title,omitempty"`
	RefusedHeadSHA  string          `json:"refused_head_sha,omitempty"`
}

// stepKinds is the closed list of the fixture's step kinds, each with the fields it requires. The
// capture runs each kind as capture_test.go's run says.
var stepKinds = map[string][]string{
	// envoy-dispatch's start announcement and the bind of its intake push durable, which its start
	// makes; the step waits for both.
	"dispatch_started": nil,
	// A session's registration with a consumer of its own, as a plugin registers.
	"register": {"session", "epoch"},
	// A signed GitHub webhook of a fixture of packages/envoy/scripts/fixtures/github; a second one
	// under a delivery id already sent is its redelivery.
	"github_webhook": {"event", "fixture", "delivery"},
	// A send route call under a fixed idempotency key.
	"send": {"session", "source_session", "idempotency_key", "message"},
	// A publish route call under a chosen dedupe key.
	"publish": {"topic", "source_session", "dedupe_key", "message"},
	// A claim of a role.
	"role_claim": {"session", "role"},
	// A role-lane message to a role a session holds, which the listener forwards to it.
	"role_lane_forward": {"session", "role", "envelope"},
	// A publish route call to a role no session holds, asking for nothing to be kept, which the
	// listener refuses 404 and raises the role lane's refusal exception for.
	"role_lane_refused": {"role", "message"},
	// Bytes on a role subject that are no envelope.
	"role_lane_malformed": {"role", "bytes"},
	// A claim that takes a role over from its live holder, naming it as the session it replaces.
	"takeover_claim": {"session", "role", "previous_session"},
	// A Dispatch API write, an issue created in a project made for it, which Dispatch's outbox
	// publishes.
	"dispatch_write": {"project", "title"},
	// The intake delivery of a webhook sent before, which Dispatch's intake acknowledges.
	"intake_acknowledged": {"delivery"},
	// A webhook whose pull request's head row the database refuses while the step holds it, which
	// Dispatch's intake hands back with a delay and acknowledges on its redelivery.
	"intake_handback": {"event", "fixture", "delivery", "refused_head_sha"},
	// A natstail run that tails one envelope the capture publishes on its subject.
	"natstail": {"subject", "envelope"},
	// A publish route call on a topic the listener's NATS user may not publish to.
	"publish_denied": {"topic", "source_session", "dedupe_key", "message"},
	// A send whose publish the listener's recorder holds back until the route has answered.
	"send_unacknowledged": {"session", "source_session", "idempotency_key", "message"},
	// A send to a session whose subject the deployed stream has stopped capturing.
	"send_undeployed": {"session", "source_session", "idempotency_key", "message"},
	// One request of each endpoint of the catch-up service, run only where the baseline carries it.
	"catchup_endpoints": nil,
}

// idempotencyKey is the form of a send's idempotency key: 32 lower-case hex digits.
var idempotencyKey = regexp.MustCompile(`^[0-9a-f]{32}$`)

// headSHA is the form of a commit's whole id, the head a step's database refusal names.
var headSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)

// readInputs is the fixture, which fails t where it does not decode or holds a field no step has.
func readInputs(t testing.TB) inputs {
	t.Helper()
	var read inputs
	decoder := json.NewDecoder(bytes.NewReader(inputsJSON))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&read); err != nil {
		t.Fatalf("read inputs.json: %v", err)
	}
	return read
}

// readDeltas is deltas.json, which fails t where it does not decode.
func readDeltas(t testing.TB) wirerecord.Deltas {
	t.Helper()
	var read wirerecord.Deltas
	decoder := json.NewDecoder(bytes.NewReader(deltasJSON))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&read); err != nil {
		t.Fatalf("read deltas.json: %v", err)
	}
	return read
}

// field is the value of step's field name, as the fixture spells it.
func (s step) field(name string) string {
	return map[string]string{
		"session": s.Session, "epoch": s.Epoch, "source_session": s.SourceSession,
		"previous_session": s.PreviousSession, "role": s.Role, "event": s.Event, "fixture": s.Fixture,
		"delivery": s.Delivery, "idempotency_key": s.IdempotencyKey, "dedupe_key": s.DedupeKey,
		"topic": s.Topic, "subject": s.Subject, "message": s.Message, "envelope": string(s.Envelope),
		"bytes": s.Bytes, "project": s.Project, "title": s.Title, "refused_head_sha": s.RefusedHeadSHA,
	}[name]
}

// The fixture holds a step of every kind the capture declares and no other kind, each step with a
// name and every field its kind requires, its keys and envelopes of the forms the programs take,
// and the identities every program runs with; deltas.json decodes.
func TestTheFixtureHoldsEachStepKind(t *testing.T) {
	t.Parallel()
	fixture := readInputs(t)
	readDeltas(t)
	for name, value := range map[string]string{
		"machine_id": fixture.MachineID, "webhook_secret": fixture.WebhookSecret,
		"dispatch_token": fixture.DispatchToken, "dispatch_login": fixture.DispatchLogin,
		"catchup.session": fixture.Catchup.Session, "catchup.context": fixture.Catchup.Context,
		"catchup.daemon_token": fixture.Catchup.DaemonToken, "catchup.operator": fixture.Catchup.Operator,
	} {
		if value == "" {
			t.Errorf("inputs.json names no %s", name)
		}
	}
	seen := map[string]bool{}
	for i, each := range fixture.Steps {
		required, known := stepKinds[each.Kind]
		if !known {
			t.Errorf("step %d is of the kind %q, which the capture does not declare", i+1, each.Kind)
			continue
		}
		seen[each.Kind] = true
		if each.Name == "" {
			t.Errorf("step %d (%s) has no name", i+1, each.Kind)
		}
		for _, name := range required {
			if each.field(name) == "" {
				t.Errorf("step %d (%s) has no %s", i+1, each.Kind, name)
			}
		}
		if each.IdempotencyKey != "" && !idempotencyKey.MatchString(each.IdempotencyKey) {
			t.Errorf("step %d (%s) has the idempotency key %q, which is not 32 lower-case hex digits", i+1, each.Kind, each.IdempotencyKey)
		}
		if each.RefusedHeadSHA != "" && !headSHA.MatchString(each.RefusedHeadSHA) {
			t.Errorf("step %d (%s) refuses the head %q, which is not a whole commit id", i+1, each.Kind, each.RefusedHeadSHA)
		}
		if len(each.Envelope) > 0 {
			var envelope struct {
				EventID string `json:"event_id"`
				Topic   string `json:"topic"`
			}
			if err := json.Unmarshal(each.Envelope, &envelope); err != nil || envelope.EventID == "" || envelope.Topic == "" {
				t.Errorf("step %d (%s) has an envelope with no event_id or topic: %v", i+1, each.Kind, err)
			}
		}
	}
	for _, kind := range slices.Sorted(maps.Keys(stepKinds)) {
		if !seen[kind] {
			t.Errorf("inputs.json holds no step of the kind %q", kind)
		}
	}
}
