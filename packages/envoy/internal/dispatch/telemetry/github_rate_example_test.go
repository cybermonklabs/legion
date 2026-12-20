package telemetry_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

// githubRateExample is INFRA-3663's example of a github_rate message, checked in as it is published
// in dispatch://INFRA-3663/artifact/ci-lane-examples-json, file version 10 (kinds.github_rate): its
// subject and the subjects of the other scopes, its Nats-Msg-Id, every envelope field and every
// payload key. The one-record case publishes it as its message 14.
var githubRateExample = filepath.Join("testdata", "ci_lane_examples", "github_rate.json")

// githubRateNullable are the payload keys whose value may be JSON null where the example's is not:
// previous_read_at on seq 1 (I3), and the App's and the installation's ids of a scope that names
// none (the examples' rule: every key present, null where a value is null).
var githubRateNullable = []string{"payload.previous_read_at", "payload.app_id", "payload.installation_id"}

// jsonType is the JSON type of a value json.Unmarshal decoded into an any.
func jsonType(value any) string {
	switch value.(type) {
	case nil:
		return "null"
	case bool:
		return "boolean"
	case float64:
		return "number"
	case string:
		return "string"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	}
	return fmt.Sprintf("%T", value)
}

// shapeProblems compares got with the example's shape at path: an object holds exactly the
// example's keys, each value of the example's JSON type (null where path is nullable), recursively;
// each element of an array takes the shape of the example's first element that holds no empty
// array (exampleElement).
func shapeProblems(path string, example, got any, nullable []string) []string {
	if got == nil && slices.Contains(nullable, path) {
		return nil
	}
	if jsonType(example) != jsonType(got) {
		return []string{fmt.Sprintf("%s is %s, the example's is %s", path, jsonType(got), jsonType(example))}
	}
	var problems []string
	switch example := example.(type) {
	case map[string]any:
		got := got.(map[string]any)
		for _, key := range slices.Sorted(maps.Keys(example)) {
			value, ok := got[key]
			if !ok {
				problems = append(problems, fmt.Sprintf("%s.%s is missing", path, key))
				continue
			}
			problems = append(problems, shapeProblems(path+"."+key, example[key], value, nullable)...)
		}
		for _, key := range slices.Sorted(maps.Keys(got)) {
			if _, ok := example[key]; !ok {
				problems = append(problems, fmt.Sprintf("%s.%s is no key of the example", path, key))
			}
		}
	case []any:
		element := exampleElement(example)
		for i, each := range got.([]any) {
			problems = append(problems, shapeProblems(fmt.Sprintf("%s[%d]", path, i), element, each, nullable)...)
		}
	}
	return problems
}

// exampleElement is the element of an example's array whose shape each element of a value's array
// takes: the first that holds no empty array, as the example's callers[0] holds calls and its
// callers[2] holds calls: []; or the first, where each holds one.
func exampleElement(elements []any) any {
	for _, each := range elements {
		if !holdsEmptyArray(each) {
			return each
		}
	}
	if len(elements) > 0 {
		return elements[0]
	}
	return nil
}

// holdsEmptyArray says whether value is, or holds at any depth, an empty array.
func holdsEmptyArray(value any) bool {
	switch value := value.(type) {
	case []any:
		return len(value) == 0 || slices.ContainsFunc(value, holdsEmptyArray)
	case map[string]any:
		return slices.ContainsFunc(slices.Collect(maps.Values(value)), holdsEmptyArray)
	}
	return false
}

// githubRateShape decodes a github_rate message into its envelope and its payload, the payload
// read from the envelope's payload string, for shapeProblems.
func githubRateShape(t *testing.T, data []byte) (envelope, payload map[string]any) {
	t.Helper()
	if err := json.Unmarshal(data, &envelope); err != nil {
		t.Fatalf("decode the envelope: %v", err)
	}
	text, ok := envelope["payload"].(string)
	if !ok {
		t.Fatalf("the envelope's payload is %s, want a JSON string", jsonType(envelope["payload"]))
	}
	if err := json.Unmarshal([]byte(text), &payload); err != nil {
		t.Fatalf("decode the payload: %v", err)
	}
	return envelope, payload
}

// githubRateFixtureMessages are the github_rate messages of the store's fixtures, each as its route
// builds it: the one-record case's, and c-github-use's (testdata/github-use).
func githubRateFixtureMessages(t *testing.T) []telemetrytest.Message {
	t.Helper()
	loaded, err := telemetrytest.LoadCase(githubRateCase)
	if err != nil {
		t.Fatal(err)
	}
	githubUse, err := telemetrytest.LoadGithubUseFixture(filepath.Join(githubUseDir, "fixture.json"))
	if err != nil {
		t.Fatal(err)
	}
	var messages []telemetrytest.Message
	for _, publish := range append(loaded.Publishes, githubUse...) {
		built, err := publish.Messages()
		if err != nil {
			t.Fatal(err)
		}
		messages = append(messages, built...)
	}
	return messages
}

// holdIDRule is the example's rule for a hold's id (embedded_times): the number its pattern takes
// from the id is the hold's started_at in unix milliseconds.
func holdIDRule(t *testing.T, rules []struct{ Where, Pattern, Unit, Equals string }) *regexp.Regexp {
	t.Helper()
	for _, rule := range rules {
		if rule.Where == "payload.holds_set[0].hold_id" && rule.Equals == "payload.holds_set[0].started_at" && rule.Unit == "ms" {
			return regexp.MustCompile(rule.Pattern)
		}
	}
	t.Fatalf("%s gives no rule for a hold id's started_at in ms", githubRateExample)
	return nil
}

// holdIDProblems are the holds of payload whose hold_id breaks rule (holdIDRule).
func holdIDProblems(rule *regexp.Regexp, payload map[string]any) []string {
	var problems []string
	holds, _ := payload["holds_set"].([]any)
	for i, each := range holds {
		hold, _ := each.(map[string]any)
		id, _ := hold["hold_id"].(string)
		started, _ := hold["started_at"].(string)
		at, err := time.Parse(time.RFC3339Nano, started)
		if match := rule.FindStringSubmatch(id); match == nil || err != nil || match[1] != strconv.FormatInt(at.UnixMilli(), 10) {
			problems = append(problems, fmt.Sprintf("payload.holds_set[%d].hold_id %q does not carry its started_at %q in unix ms", i, id, started))
		}
	}
	return problems
}

// Each github_rate message of the store's fixtures has exactly the keys of INFRA-3663's example of
// the kind and their JSON types, its envelope and its payload, recursively; a payload key the
// examples' rule lets be null may be null. Its dedupe_key and source_event_id are one id, as the
// example's are, and each hold's id carries its started_at in ms, by the example's rule. Controls:
// the case's first message with one payload key renamed fails, naming the key it lacks and the key
// the example lacks, and so does one with an envelope key renamed; and a hold whose id carries its
// until fails the hold id rule.
func TestEachGithubRateFixtureHasTheExamplesKeysAndTypes(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(githubRateExample)
	if err != nil {
		t.Fatal(err)
	}
	var example struct {
		Envelope      map[string]any                                  `json:"envelope"`
		Payload       map[string]any                                  `json:"payload"`
		EmbeddedTimes []struct{ Where, Pattern, Unit, Equals string } `json:"embedded_times"`
	}
	if err := json.Unmarshal(data, &example); err != nil {
		t.Fatal(err)
	}
	if len(example.Envelope) == 0 || len(example.Payload) == 0 {
		t.Fatalf("%s holds an envelope of %d keys and a payload of %d, want both", githubRateExample, len(example.Envelope), len(example.Payload))
	}
	rule := holdIDRule(t, example.EmbeddedTimes)
	messages := githubRateFixtureMessages(t)
	if len(messages) == 0 {
		t.Fatal("UNKNOWN: the fixtures hold no github_rate message, so the check reads nothing")
	}
	holds := 0
	for _, message := range messages {
		envelope, payload := githubRateShape(t, message.Data)
		problems := append(shapeProblems("envelope", example.Envelope, envelope, nil), shapeProblems("payload", example.Payload, payload, githubRateNullable)...)
		problems = append(problems, holdIDProblems(rule, payload)...)
		if list, _ := payload["holds_set"].([]any); len(list) > 0 {
			holds += len(list)
		}
		if envelope["dedupe_key"] != envelope["source_event_id"] {
			problems = append(problems, "the dedupe_key is not the source_event_id")
		}
		if len(problems) > 0 {
			t.Errorf("the message on %s differs from the example in shape:\n%s", message.Subject, strings.Join(problems, "\n"))
		}
	}
	if holds == 0 {
		t.Fatal("UNKNOWN: the fixtures hold no hold, so the hold id rule read nothing")
	}
	t.Logf("%d github_rate messages of the fixtures have the example's keys and JSON types, and their %d holds the example's hold id rule", len(messages), holds)

	_, held := githubRateShape(t, messages[0].Data)
	hold := held["holds_set"].([]any)[0].(map[string]any)
	until, err := time.Parse(time.RFC3339Nano, hold["until"].(string))
	if err != nil {
		t.Fatal(err)
	}
	id := hold["hold_id"].(string)
	hold["hold_id"] = id[:strings.LastIndex(id, "@")+1] + strconv.FormatInt(until.UnixMilli(), 10)
	if problems := holdIDProblems(rule, held); len(problems) != 1 {
		t.Errorf("control: a hold whose id carries its until answers %q, want it named", problems)
	}

	envelope, payload := githubRateShape(t, messages[0].Data)
	payload["leave"] = payload["leaving"]
	delete(payload, "leaving")
	problems := shapeProblems("payload", example.Payload, payload, githubRateNullable)
	if !slices.Contains(problems, "payload.leaving is missing") || !slices.Contains(problems, "payload.leave is no key of the example") {
		t.Errorf("control: a payload with leaving renamed leave answers %q, want both keys named", problems)
	}
	envelope["dedupe"] = envelope["dedupe_key"]
	delete(envelope, "dedupe_key")
	if problems := shapeProblems("envelope", example.Envelope, envelope, nil); !slices.Contains(problems, "envelope.dedupe_key is missing") {
		t.Errorf("control: an envelope with dedupe_key renamed answers %q, want it named", problems)
	}
}

// The one-record case publishes the example of the kind as it is: one of its stored publishes
// carries the example's subject and its envelope, field for field, so the case cannot drift from a
// new version of the example while the shape test still passes. Control: the example with its
// event_id taken out matches no publish of the case.
func TestTheGithubRateCasePublishesTheExample(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(githubRateExample)
	if err != nil {
		t.Fatal(err)
	}
	var example struct {
		Subject  string         `json:"subject"`
		Envelope map[string]any `json:"envelope"`
	}
	if err := json.Unmarshal(data, &example); err != nil {
		t.Fatal(err)
	}
	loaded, err := telemetrytest.LoadCase(githubRateCase)
	if err != nil {
		t.Fatal(err)
	}
	matches := func(envelope map[string]any) int {
		n := 0
		for _, publish := range loaded.Publishes {
			if publish.Route != "stored" || publish.Subject != example.Subject {
				continue
			}
			var body map[string]any
			if err := json.Unmarshal(publish.Body, &body); err != nil {
				t.Fatalf("%s: %v", publish.Path, err)
			}
			if reflect.DeepEqual(body, envelope) {
				n++
			}
		}
		return n
	}
	if n := matches(example.Envelope); n != 1 {
		t.Errorf("%d stored publishes of the case carry the example's subject %s and envelope, want 1", n, example.Subject)
	}
	altered := maps.Clone(example.Envelope)
	delete(altered, "event_id")
	if n := matches(altered); n != 0 {
		t.Errorf("control: %d stored publishes match the example without its event_id, want none, so the check can fail", n)
	}
}

// The github-rate route puts a message on the subject the example gives its scope, for each of
// the three: the example's own installation message on its subject, and the same payload as an
// App's and as a program's none scope on the subjects other_subjects names for them.
func TestTheGithubRateRouteGivesTheExamplesSubjects(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(githubRateExample)
	if err != nil {
		t.Fatal(err)
	}
	var example struct {
		Subject       string         `json:"subject"`
		Payload       map[string]any `json:"payload"`
		OtherSubjects []string       `json:"other_subjects"`
	}
	if err := json.Unmarshal(data, &example); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"installation": example.Subject}
	for _, other := range example.OtherSubjects {
		subject, kind, ok := strings.Cut(strings.TrimSuffix(other, ")"), " (scope_kind ")
		if !ok {
			t.Fatalf("the example's other subject %q names no scope_kind", other)
		}
		want[kind] = subject
	}
	if len(want) != 3 {
		t.Fatalf("the example gives subjects for %v, want installation, app and none", slices.Sorted(maps.Keys(want)))
	}
	subjectOf := func(scopeKind, scopeID string) string {
		t.Helper()
		payload := maps.Clone(example.Payload)
		payload["scope_kind"], payload["scope_id"] = scopeKind, scopeID
		body, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		messages, err := (telemetrytest.Publish{Route: "github-rate", Payload: body}).Messages()
		if err != nil || len(messages) != 1 {
			t.Fatalf("the route built %d messages of scope %s, %v; want one", len(messages), scopeKind, err)
		}
		return messages[0].Subject
	}
	for _, scope := range [][2]string{{"installation", "171974194"}, {"app", "5341305"}, {"none", "dispatch"}} {
		if got := subjectOf(scope[0], scope[1]); got != want[scope[0]] {
			t.Errorf("the route puts a message of scope %s on %s, want the example's %s", scope[0], got, want[scope[0]])
		}
	}
}
