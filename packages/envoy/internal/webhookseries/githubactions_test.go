package webhookseries

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The fixtures this file reads, each with the command that captured it in testdata/README.md:
// octokit/webhooks' schema files at the commit the action list follows, by event, and the App's
// subscribed events, read live.
const (
	schemaFixture    = "octokit-webhooks-aa80c24a-actions.json"
	appEventsFixture = "legion-envoy-app-events.json"
)

// readJSONFixture decodes the fixture name of testdata into v.
func readJSONFixture(t *testing.T, name string, v any) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("read the fixture %s (testdata/README.md captures it): %v", name, err)
	}
	if err := json.Unmarshal(raw, v); err != nil {
		t.Fatalf("decode the fixture %s: %v", name, err)
	}
}

// schemaActions is each event's actions in octokit/webhooks' schema at the commit the action list
// follows: the names of its files <action>.schema.json, and none for an event whose directory
// holds only event.schema.json.
func schemaActions(t *testing.T) map[string][]string {
	t.Helper()
	var files map[string][]string
	readJSONFixture(t, schemaFixture, &files)
	actions := make(map[string][]string, len(files))
	for event, names := range files {
		actions[event] = []string{}
		for _, name := range names {
			if action, ok := strings.CutSuffix(name, ".schema.json"); ok && action != "event" {
				actions[event] = append(actions[event], action)
			}
		}
	}
	return actions
}

// actionListFaults is each way the list in code (events) breaks the schema (schema): an event the
// schema lacks, an action of an event that the schema names and the list lacks, and one the list
// holds that the schema does not name for that event, each naming the event and the action.
func actionListFaults(events []appEvent, schema map[string][]string) []string {
	var faults []string
	for _, event := range events {
		named, ok := schema[event.name]
		if !ok {
			faults = append(faults, fmt.Sprintf("%s: the schema has no directory of this event", event.name))
			continue
		}
		for _, action := range named {
			if !slices.Contains(event.actions, action) {
				faults = append(faults, fmt.Sprintf("%s: the schema names the action %q, which the list lacks", event.name, action))
			}
		}
		for _, action := range event.actions {
			if !slices.Contains(named, action) {
				faults = append(faults, fmt.Sprintf("%s: the list holds the action %q, which the schema does not name", event.name, action))
			}
		}
	}
	return faults
}

// The action list holds, for each event of appEvents, every action octokit/webhooks' schema names
// for that event at commit aa80c24a3f55354465b8b1438d33dd5602956d0d, and no action the schema does
// not name: the test names the event and the action of each difference. appEvents is the union of
// the App's live events, each event GitHub sends every App, and each event an approved spec
// subscribes the App to, workflow_job among them, each entry with its source beside it.
func TestTheActionListHoldsEveryActionTheSchemaNamesForEachAppEvent(t *testing.T) {
	t.Parallel()
	if faults := actionListFaults(appEvents, schemaActions(t)); len(faults) > 0 {
		t.Fatalf("the action list differs from octokit/webhooks' schema at aa80c24a:\n%s", strings.Join(faults, "\n"))
	}

	var live []string
	readJSONFixture(t, appEventsFixture, &live)
	bySource := map[eventSource][]string{}
	for _, event := range appEvents {
		bySource[event.source] = append(bySource[event.source], event.name)
	}
	for _, source := range []struct {
		source eventSource
		want   []string
	}{
		{sourceLiveEvents, live},
		{sourceEveryApp, []string{"installation", "installation_repositories", "github_app_authorization", "ping"}},
		{sourceApprovedSpec, []string{"workflow_job"}},
	} {
		got, want := slices.Sorted(slices.Values(bySource[source.source])), slices.Sorted(slices.Values(source.want))
		if !slices.Equal(got, want) {
			t.Errorf("appEvents names %v from %q; want %v", got, source.source, want)
		}
	}
	if len(bySource) != 3 {
		t.Errorf("appEvents names %d sources; want the 3 eventSource values: %v", len(bySource), bySource)
	}
	names := make([]string, 0, len(appEvents))
	for _, event := range appEvents {
		if slices.Contains(names, event.name) {
			t.Errorf("appEvents names %s twice", event.name)
		}
		names = append(names, event.name)
	}
}

// The App's manifest (scripts/github-apps/envoy.json at the repository's root) subscribes a new
// App to events that are each among the App's live events, so the action list, which holds every
// live event, holds every event the manifest names.
func TestTheAppManifestEventsAreAmongTheAppsLiveEvents(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "scripts", "github-apps", "envoy.json"))
	if err != nil {
		t.Fatalf("read the App's manifest: %v", err)
	}
	var manifest struct {
		DefaultEvents []string `json:"default_events"`
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatalf("decode the App's manifest: %v", err)
	}
	if len(manifest.DefaultEvents) == 0 {
		t.Fatalf("the App's manifest names no default_events:\n%s", raw)
	}
	var live []string
	readJSONFixture(t, appEventsFixture, &live)
	for _, event := range manifest.DefaultEvents {
		if !slices.Contains(live, event) {
			t.Errorf("the App's manifest subscribes %s, which is not among the App's live events %v", event, live)
		}
	}
}
