package telemetry_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

// recordFixtures is the directory of the events the outbox publishes for a run's records, which
// the outbox's TestAStepRecordedGoesOutQuietOnItsRecordSubjectAlone writes under -update and holds
// to what it publishes otherwise, from this package's directory.
var recordFixtures = filepath.Join("..", "..", "..", "..", "contracts", "fixtures", "dispatch-events")

// The dispatch-record case is what Dispatch's outbox publishes for a run's records: each publish is
// a dispatch-outbox publish, whose envelope outbox.Envelope builds, of an event the outbox's own
// test published, read from the record fixtures that test writes: the run's first plan, then its
// step's start and its end. Each event is the fixture's whole but for its id and created_at, which
// no two runs of that test share and which the fixture's own check leaves out too, so a field the
// outbox renames, adds or drops fails here until the case carries it.
func TestTheDispatchRecordCaseIsTheOutboxsRecordEvents(t *testing.T) {
	loaded, err := telemetrytest.LoadCase(filepath.Join("testdata", "one-record", "dispatch-record"))
	if err != nil {
		t.Fatal(err)
	}
	fixture := func(name string) []map[string]any {
		data, err := os.ReadFile(filepath.Join(recordFixtures, name))
		if err != nil {
			t.Fatal(err)
		}
		var events []map[string]any
		if err := json.Unmarshal(data, &events); err != nil {
			t.Fatalf("decode %s: %v", name, err)
		}
		return events
	}
	plans, steps := fixture("plan-recorded.json"), fixture("step-recorded.json")
	if len(plans) < 1 || len(steps) < 2 {
		t.Fatalf("the record fixtures hold %d plan.recorded and %d step.recorded events, want a plan and a step's start and end", len(plans), len(steps))
	}
	want := []map[string]any{plans[0], steps[0], steps[1]}
	if len(loaded.Publishes) != len(want) {
		t.Fatalf("the dispatch-record case holds %d publishes, want %d: the run's first plan and its step's start and end", len(loaded.Publishes), len(want))
	}
	for i, publish := range loaded.Publishes {
		if publish.Route != "dispatch-outbox" {
			t.Errorf("%s: route %q, want dispatch-outbox, whose envelope is the outbox's own (outbox.Envelope)", publish.Path, publish.Route)
			continue
		}
		var event map[string]any
		if err := json.Unmarshal(publish.Event, &event); err != nil {
			t.Fatalf("%s: decode the event: %v", publish.Path, err)
		}
		got, expected := withoutRunStamps(event), withoutRunStamps(want[i])
		if !reflect.DeepEqual(got, expected) {
			t.Errorf("%s: the event differs from the outbox's %s event it copies from the record fixtures, but for its id and created_at:\ngot  %v\nwant %v", publish.Path, want[i]["type"], got, expected)
		}
	}
}

// withoutRunStamps is event without its id and created_at, the two fields no two runs of the
// outbox's test share.
func withoutRunStamps(event map[string]any) map[string]any {
	kept := map[string]any{}
	for key, value := range event {
		if key != "id" && key != "created_at" {
			kept[key] = value
		}
	}
	return kept
}
