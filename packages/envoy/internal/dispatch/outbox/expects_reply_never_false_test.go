package outbox

//ci:reads packages/contracts/src/dispatch-api*.ts dispatchEventTypes globs ../../../../contracts/src/dispatch-api*.ts and reads each module the glob finds (the .test.ts files skips apart)
//ci:reads packages/envoy/internal/dispatch/**/*.go !**/*_test.go TestNoDispatchServerPathWritesExpectsReplyFalse walks .. (packages/envoy/internal/dispatch) and parses every non-test .go file for a contracts.ExpectsReplyNone selector

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// No path of the Dispatch server writes expects_reply as the JSON literal false. A listener built
// before #2903 reads the field only as a string: a targeted send carrying false is answered 400,
// and a bus envelope carrying it fails that listener's decode and is acknowledged and dropped. So
// a server rolled ahead of the listeners of its deployment must say nothing about a reply rather
// than say false, and this test is what holds that for every path at once until every listener of
// a deployment is at or after #2903.
//
// It reads two things:
//
//   - every event type the outbox can build an envelope for, taken from the contract's own
//     DispatchEvent union (packages/contracts/src/dispatch-api.ts), so a type added there is
//     covered here without an edit. Each is built as an issue's event and as a document's, the
//     two owners envelope() has, marshalled as the bus marshals it, and refused if the field is
//     present as anything but "optional" or "required".
//
//   - the server's own source under internal/dispatch, refused if any of it names
//     ExpectsReplyNone, the one value that marshals to false, under either package that declares
//     it: listenerwire, and contracts, which names listenerwire's. That covers the paths no
//     envelope of this package builds: the comment and message deliveries' HTTP body
//     (internal/dispatch/api, internal/dispatch/envoy), whatever their delivery mode.
//     The read is of each file's syntax tree, so the constant named in a comment - as
//     commentExpectsReply's and envelope()'s say what removes the workaround - is not a hit.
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
					item, err := envelope(event, "spec")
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

	t.Run("no source under internal/dispatch names the value that marshals to false", func(t *testing.T) {
		t.Parallel()
		fileSet := token.NewFileSet()
		err := filepath.WalkDir("..", func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			parsed, err := parser.ParseFile(fileSet, path, nil, parser.SkipObjectResolution)
			if err != nil {
				return fmt.Errorf("parse %s: %w", path, err)
			}
			ast.Inspect(parsed, func(node ast.Node) bool {
				selector, ok := node.(*ast.SelectorExpr)
				if !ok || selector.Sel.Name != "ExpectsReplyNone" {
					return true
				}
				pkg, ok := selector.X.(*ast.Ident)
				if !ok || (pkg.Name != "contracts" && pkg.Name != "listenerwire") {
					return true
				}
				t.Errorf(
					"%s names %s.ExpectsReplyNone, which marshals to the JSON literal false "+
						"no listener built before #2903 can read; leave the field out instead",
					fileSet.Position(selector.Pos()), pkg.Name,
				)
				return false
			})
			return nil
		})
		if err != nil {
			t.Fatalf("walk internal/dispatch: %v", err)
		}
	})
}

// dispatchEventTypes are the event types of the contract's DispatchEvent union, the one list of
// what an event's type may be. Reading the TypeScript is reading the source of truth: Go holds no
// enumeration of its own, and a type added to the union is one the outbox will be handed.
//
// The union is looked for in every module of the contract rather than in `dispatch-api.ts`, which
// is the re-export barrel over the modules the contract is split into: the union lives in
// `dispatch-api-events.ts` today, and a later split that moves it again must not make this test
// read an empty list and pass.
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
		// The next top-level declaration ends the union.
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
	// The two types this workaround is about, so a union this stopped reading fails here rather
	// than passing over an empty list.
	for _, required := range []string{"ask.answered", "artifact.approved"} {
		if !seen[required] {
			t.Fatalf("read %d event types from %s, none of them %s", len(types), contract, required)
		}
	}
	return types
}
