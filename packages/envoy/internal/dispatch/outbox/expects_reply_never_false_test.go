package outbox

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestNoDispatchServerPathWritesExpectsReplyFalse(t *testing.T) {
	t.Parallel()
	t.Run("no envelope the outbox builds carries false", func(t *testing.T) {
		t.Parallel()
		types := dispatchEventTypes(t)
		for _, eventType := range types {
			for _, owner := range []struct {
				name  string
				event model.Event
			}{
				{name: "on an issue", event: model.Event{ID: 1, IssueKey: new("T-1")}},
				{name: "on a document", event: model.Event{
					ID: 2, Project: "TEST", ArtifactID: new("00000000-0000-0000-0000-000000000040"),
				}},
			} {
				reconciles := eventType == contracts.TaskDependencyChangedEvent
				if reconciles && owner.event.IssueKey == nil {
					continue
				}
				t.Run(eventType+" "+owner.name, func(t *testing.T) {
					t.Parallel()
					event := owner.event
					event.Type = eventType
					event.CreatedAt = fixtureTime
					event.Payload = map[string]any{
						"id":          "00000000-0000-0000-0000-000000000030",
						"artifact_id": "00000000-0000-0000-0000-000000000040",
						"answer":      "Approve",
						"urgency":     "high",
					}
					if reconciles {
						event.Project, event.Payload = "TEST", model.WorkflowTaskDependencyChangedEventPayload{Pending: true}
					}
					item, err := envelope(event, "spec", nil)
					if err != nil {
						t.Fatalf("envelope: %v", err)
					}
					if err := item.Validate(); err != nil {
						t.Fatalf("validate envelope: %v", err)
					}
					raw, err := json.Marshal(item)
					if err != nil {
						t.Fatalf("marshal envelope: %v", err)
					}
					var fields map[string]json.RawMessage
					if err := json.Unmarshal(raw, &fields); err != nil {
						t.Fatalf("decode envelope %s: %v", raw, err)
					}
					got, present := fields["expects_reply"]
					if !present {
						return
					}
					if word := string(got); word != `"optional"` && word != `"required"` {
						t.Fatalf("expects_reply of %s = %s, want it absent, \"optional\" or \"required\"", eventType, word)
					}
				})
			}
		}
	})
}

func dispatchEventTypes(t *testing.T) []string {
	t.Helper()
	const contractDir = "../../../../contracts/src"
	modules, err := filepath.Glob(filepath.Join(contractDir, "dispatch-api*.ts"))
	if err != nil {
		t.Fatalf("list %s: %v", contractDir, err)
	}
	var lines []string
	start := -1
	var contract string
	for _, module := range modules {
		if strings.HasSuffix(module, ".test.ts") {
			continue
		}
		source, err := os.ReadFile(module)
		if err != nil {
			t.Fatalf("read %s: %v", module, err)
		}
		moduleLines := strings.Split(string(source), "\n")
		for index, line := range moduleLines {
			if strings.HasPrefix(line, "export type DispatchEvent =") {
				if start >= 0 {
					t.Fatalf("%s and %s both declare the DispatchEvent union", contract, module)
				}
				contract, lines, start = module, moduleLines, index+1
				break
			}
		}
	}
	if start < 0 {
		t.Fatalf("no module of %s declares a DispatchEvent union", contractDir)
	}
	pattern := regexp.MustCompile(`readonly type: "([a-z_.]+)"`)
	seen := map[string]bool{}
	var types []string
	for _, line := range lines[start:] {
		if strings.HasPrefix(line, "export ") {
			break
		}
		match := pattern.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		if seen[match[1]] {
			continue
		}
		seen[match[1]] = true
		types = append(types, match[1])
	}
	for _, required := range []string{"ask.answered", "artifact.approved"} {
		if !seen[required] {
			t.Fatalf("read %d event types from %s, none of them %s", len(types), contract, required)
		}
	}
	return types
}
