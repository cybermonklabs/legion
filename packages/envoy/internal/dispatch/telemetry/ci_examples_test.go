package telemetry_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

// laneExamplesDir holds the CI lane's example messages the store's fixtures are built from:
// INFRA-3663's ci-lane-examples-json, version 2 (dispatch://INFRA-3663/artifact/ci-lane-examples-json,
// token sha256:0503727af1f7cc98b2762485bbfb1a3a70288d67d290238c4dd6055c8cb69203), each entry of a
// kind the fixtures publish as its own file, <kind>.json, as the artifact holds it: the subject,
// the headers, the envelope, whose payload is a JSON string, and INFRA-3663's notes on the entry.
const laneExamplesDir = "testdata/ci-lane-examples"

// ciFixtureDirs are the case directories whose CI-lane messages must have their example's shape.
var ciFixtureDirs = []string{"testdata/ci-reader"}

// rawGitHubKinds are the lane kinds whose payload is GitHub's body as GitHub sent it, so only their
// envelope has a shape of INFRA-3663's.
var rawGitHubKinds = []string{"workflow_job", "workflow_run", "check_run", "check_suite", "status"}

// rawMembers are the payload members of a kind that hold GitHub's own answer, whose keys GitHub
// sets and no example fixes: the shape check reads their JSON type and nothing under it.
var rawMembers = map[string][]string{
	"repair":           {"body"},
	"repository_rules": {"rules", "branch_protection"},
	"cancel_cause":     {"annotations"},
}

// laneExample is one example of the artifact: its name (the file's), the kind it is of (the last
// token of its subject), its envelope's keys and types, its payload, decoded, and the values its
// entry allows for a payload member (allowed_values).
type laneExample struct {
	name, kind string
	envelope   map[string]any
	payload    map[string]any
	allowed    map[string][]string
}

// Every CI-lane message the store's fixtures publish has the shape of INFRA-3663's example of its
// kind (laneExamplesDir): its envelope exactly the example's keys, each of the example's JSON
// type, and, for a kind INFRA-3663's Dispatch writes, its payload the same, recursively, but for
// the members that hold GitHub's own answer (rawMembers), whose type alone is read. A kind with two
// examples (repair: a marker's repair and a listing's last message) admits each key either has, and
// requires the keys both have; a payload with a part (hook_deliveries) takes the example of its
// part. A null in the example or the fixture matches any type: it is a value the field may hold.
// A member the entry lists values for (allowed_values, such as a repair's reason) holds one of them.
// The control renames one key of a fixture's payload and must see the check fail on that key.
func TestEachCILaneFixtureHasItsExamplesKeysAndTypes(t *testing.T) {
	t.Parallel()
	examples := readLaneExamples(t)
	checked := 0
	var firstPayload map[string]any
	var firstKind string
	for _, dir := range ciFixtureDirs {
		loaded, err := telemetrytest.LoadCase(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, publish := range loaded.Publishes {
			messages, err := publish.Messages()
			if err != nil {
				t.Fatalf("%s: %v", publish.Path, err)
			}
			for _, message := range messages {
				if !strings.HasPrefix(message.Subject, "notifications.ci.") {
					continue
				}
				envelope, payload := decodeLaneMessage(t, publish.Path, message.Data)
				kind := message.Subject[strings.LastIndexByte(message.Subject, '.')+1:]
				for _, problem := range laneShapeProblems(examples, kind, envelope, payload) {
					t.Errorf("%s: %s", publish.Path, problem)
				}
				if firstPayload == nil && !slices.Contains(rawGitHubKinds, kind) {
					firstPayload, firstKind = payload, kind
				}
				checked++
			}
		}
	}
	if checked == 0 || firstPayload == nil {
		t.Fatalf("the fixtures %v hold %d CI-lane messages and none of a kind Dispatch writes: the check read nothing", ciFixtureDirs, checked)
	}
	renamed := maps.Clone(firstPayload)
	key := slices.Sorted(maps.Keys(renamed))[0]
	renamed[key+"_renamed"] = renamed[key]
	delete(renamed, key)
	envelope := map[string]any{}
	for name, value := range examples[firstKind][0].envelope {
		envelope[name] = value
	}
	problems := laneShapeProblems(examples, firstKind, envelope, renamed)
	if !slices.ContainsFunc(problems, func(problem string) bool { return strings.Contains(problem, key) }) {
		t.Errorf("control: a %s payload with %q renamed %q gives %v, want a problem naming %q", firstKind, key, key+"_renamed", problems, key)
	}
	t.Logf("%d CI-lane messages have their example's shape; control: a %s payload with %q renamed fails: %v", checked, firstKind, key, problems)
}

// readLaneExamples reads every example of laneExamplesDir, by kind.
func readLaneExamples(t *testing.T) map[string][]laneExample {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(laneExamplesDir, "*.json"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("read the lane's examples in %s: %d files, %v", laneExamplesDir, len(paths), err)
	}
	examples := map[string][]laneExample{}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var entry struct {
			Subject  string              `json:"subject"`
			Envelope json.RawMessage     `json:"envelope"`
			Allowed  map[string][]string `json:"allowed_values"`
		}
		if err := json.Unmarshal(data, &entry); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		envelope, payload := decodeLaneMessage(t, path, entry.Envelope)
		kind := entry.Subject[strings.LastIndexByte(entry.Subject, '.')+1:]
		examples[kind] = append(examples[kind], laneExample{name: strings.TrimSuffix(filepath.Base(path), ".json"), kind: kind, envelope: envelope, payload: payload, allowed: entry.Allowed})
	}
	return examples
}

// decodeLaneMessage is a lane message's envelope and its payload, which the envelope carries as a
// JSON string.
func decodeLaneMessage(t *testing.T, name string, data []byte) (map[string]any, map[string]any) {
	t.Helper()
	var envelope map[string]any
	if err := json.Unmarshal(data, &envelope); err != nil {
		t.Fatalf("%s: the message is no JSON object: %v", name, err)
	}
	text, ok := envelope["payload"].(string)
	if !ok {
		t.Fatalf("%s: the envelope's payload is %T, not a JSON string", name, envelope["payload"])
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(text), &payload); err != nil {
		t.Fatalf("%s: the payload is no JSON object: %v", name, err)
	}
	return envelope, payload
}

// laneShapeProblems are the differences between a message of kind and the examples of that kind:
// the envelope's, and, for a kind INFRA-3663's Dispatch writes, the payload's.
func laneShapeProblems(examples map[string][]laneExample, kind string, envelope, payload map[string]any) []string {
	candidates := examples[kind]
	if part, ok := payload["part"]; ok {
		candidates = slices.DeleteFunc(slices.Clone(candidates), func(example laneExample) bool { return example.payload["part"] != part })
	}
	if len(candidates) == 0 {
		return []string{fmt.Sprintf("no example of kind %q (part %v) in %s", kind, payload["part"], laneExamplesDir)}
	}
	problems := objectProblems("envelope", envelope, []map[string]any{candidates[0].envelope}, nil)
	if slices.Contains(rawGitHubKinds, kind) {
		return problems
	}
	payloads := make([]map[string]any, 0, len(candidates))
	for _, example := range candidates {
		payloads = append(payloads, example.payload)
		for _, member := range slices.Sorted(maps.Keys(example.allowed)) {
			if value, ok := payload[member]; ok && !slices.Contains(example.allowed[member], fmt.Sprint(value)) {
				problems = append(problems, fmt.Sprintf("payload.%s is %v, not one of the values %s allows: %v", member, value, example.name, example.allowed[member]))
			}
		}
	}
	return append(problems, objectProblems("payload", payload, payloads, rawMembers[kind])...)
}

// objectProblems compares got with the examples of one object: a key every example has is
// required, a key some example has is admitted, and each value has the type of the first example
// that holds its key, recursively but under the members named raw.
func objectProblems(path string, got map[string]any, examples []map[string]any, raw []string) []string {
	var problems []string
	admitted := map[string]any{}
	for _, example := range examples {
		for key, value := range example {
			if _, seen := admitted[key]; !seen {
				admitted[key] = value
			}
		}
	}
	for _, key := range slices.Sorted(maps.Keys(admitted)) {
		required := true
		for _, example := range examples {
			if _, ok := example[key]; !ok {
				required = false
			}
		}
		if _, ok := got[key]; !ok && required && !slices.Contains(raw, key) {
			problems = append(problems, fmt.Sprintf("%s lacks %q, which every example of its kind has", path, key))
		}
	}
	for _, key := range slices.Sorted(maps.Keys(got)) {
		want, ok := admitted[key]
		if !ok {
			problems = append(problems, fmt.Sprintf("%s has %q, which no example of its kind has", path, key))
			continue
		}
		problems = append(problems, valueProblems(path+"."+key, got[key], want, slices.Contains(raw, key))...)
	}
	return problems
}

// valueProblems compares one value with its example's: the same JSON type, a null on either side
// matching any, and, but for a raw member, each object's keys and each array element's shape
// against the example's first element.
func valueProblems(path string, got, want any, raw bool) []string {
	if got == nil || want == nil {
		return nil
	}
	if gotType, wantType := jsonType(got), jsonType(want); gotType != wantType {
		return []string{fmt.Sprintf("%s is a JSON %s, the example's a %s", path, gotType, wantType)}
	}
	if raw {
		return nil
	}
	switch want := want.(type) {
	case map[string]any:
		return objectProblems(path, got.(map[string]any), []map[string]any{want}, nil)
	case []any:
		if len(want) == 0 {
			return nil
		}
		var problems []string
		for i, element := range got.([]any) {
			problems = append(problems, valueProblems(fmt.Sprintf("%s[%d]", path, i), element, want[0], false)...)
		}
		return problems
	}
	return nil
}

// jsonType is the JSON type of a value encoding/json decoded into an any.
func jsonType(value any) string {
	switch value.(type) {
	case map[string]any:
		return "object"
	case []any:
		return "array"
	case string:
		return "string"
	case float64:
		return "number"
	case bool:
		return "boolean"
	}
	return fmt.Sprintf("%T", value)
}
