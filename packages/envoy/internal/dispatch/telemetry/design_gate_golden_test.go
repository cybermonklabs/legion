package telemetry_test

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

// stateEventsGolden is the Legion daemon's state lane golden, which the daemon's own test writes
// from what its state lane publishes over a seeded database (packages/daemon's
// TestStateEventsGolden, internal/daemon/state_events_golden_test.go): each step of the seed, with
// each envelope of the step as the listener's publish route stores it.
var stateEventsGolden = filepath.Join("..", "..", "..", "..", "contracts", "fixtures", "daemon-api", "state-events.json")

// designGateSteps are the golden's steps whose messages the design-gate case publishes, in the
// case's file order: the root's spec registered (null to closed) and approved (closed to open).
var designGateSteps = []string{"the root's architect registers its spec", "a person approves the root's spec"}

// freshEnvelopeKeys are the envelope's members the listener's publish route mints anew at each
// publish (contracts.MessageEnvelope), so no two publishes of one message share them.
var freshEnvelopeKeys = []string{"event_id", "source_event_id", "issued_at", "trace_id"}

// The design-gate case publishes what the daemon's state lane publishes: each of its publishes,
// built through its route as the harness sends it (telemetrytest.Publish.Messages), is one
// message on the subject of the golden step's one envelope, and that envelope's every member but
// those the route mints at each publish, the payload byte for byte as the daemon encoded it. So a
// change to the message the daemon publishes, or to the golden's steps, fails here before the
// case can stand for a message the daemon no longer sends.
func TestTheDesignGateCaseIsWhatTheDaemonsStateLanePublishes(t *testing.T) {
	t.Parallel()
	loaded, err := telemetrytest.LoadCase(filepath.Join("testdata", "one-record", "design-gate"))
	if err != nil {
		t.Fatal(err)
	}
	golden := goldenEnvelopes(t, designGateSteps)
	if len(loaded.Publishes) != len(designGateSteps) {
		t.Fatalf("the design-gate case holds %d publishes, want one for each of the golden's steps %q", len(loaded.Publishes), designGateSteps)
	}
	for i, publish := range loaded.Publishes {
		messages, err := publish.Messages()
		if err != nil {
			t.Fatalf("%s: %v", publish.Path, err)
		}
		if len(messages) != 1 {
			t.Fatalf("%s: its route puts it on %d subjects, want the one the daemon publishes on", publish.Path, len(messages))
		}
		want := golden[i]
		if topic, _ := want["topic"].(string); messages[0].Subject != topic {
			t.Errorf("%s: published on %q, want %q, the topic of the golden step %q", publish.Path, messages[0].Subject, topic, designGateSteps[i])
		}
		var got map[string]any
		if err := json.Unmarshal(messages[0].Data, &got); err != nil {
			t.Fatalf("%s: its message is no envelope: %v", publish.Path, err)
		}
		for _, key := range freshEnvelopeKeys {
			delete(got, key)
			delete(want, key)
		}
		for _, key := range slices.Sorted(maps.Keys(mergedKeys(got, want))) {
			if !reflect.DeepEqual(got[key], want[key]) {
				t.Errorf("%s: its envelope's %s is %#v, want %#v, the golden step %q's", publish.Path, key, got[key], want[key], designGateSteps[i])
			}
		}
	}
}

// goldenEnvelopes are the envelopes of the golden's steps names, in that order, each as a JSON
// object: each step must be in the golden once and hold one envelope.
func goldenEnvelopes(t *testing.T, names []string) []map[string]any {
	t.Helper()
	raw, err := os.ReadFile(stateEventsGolden)
	if err != nil {
		t.Fatalf("read the daemon's state lane golden: %v", err)
	}
	var golden struct {
		Steps []struct {
			Name     string           `json:"name"`
			Messages []map[string]any `json:"messages"`
		} `json:"steps"`
	}
	if err := json.Unmarshal(raw, &golden); err != nil {
		t.Fatalf("decode the daemon's state lane golden: %v", err)
	}
	envelopes := make([]map[string]any, 0, len(names))
	for _, name := range names {
		var found []map[string]any
		for _, step := range golden.Steps {
			if step.Name == name {
				found = append(found, step.Messages...)
			}
		}
		if len(found) != 1 {
			t.Fatalf("the golden holds %d envelopes under the step %q, want one step of one envelope", len(found), name)
		}
		envelopes = append(envelopes, found[0])
	}
	return envelopes
}

// mergedKeys are the members of a and b together, each once.
func mergedKeys(a, b map[string]any) map[string]bool {
	keys := make(map[string]bool, len(a)+len(b))
	for key := range a {
		keys[key] = true
	}
	for key := range b {
		keys[key] = true
	}
	return keys
}
