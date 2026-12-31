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

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/telemetry/telemetrytest"
)

var githubRateExample = filepath.Join("testdata", "ci_lane_examples", "github_rate.json")

var githubRateNullable = []string{"payload.previous_read_at", "payload.app_id", "payload.installation_id"}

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

type githubRateCallShape struct {
	fields   map[string]any
	optional map[string]bool
}

func exampleCallShape(t *testing.T, payload map[string]any) githubRateCallShape {
	t.Helper()
	shape := githubRateCallShape{fields: map[string]any{}, optional: map[string]bool{}}
	present := map[string]int{}
	total := 0
	callers, _ := payload["callers"].([]any)
	for _, row := range callers {
		caller, _ := row.(map[string]any)
		calls, ok := caller["calls"].([]any)
		if !ok {
			t.Fatalf("example caller has no call array: %v", row)
		}
		for _, row := range calls {
			call, ok := row.(map[string]any)
			if !ok {
				t.Fatalf("example call is not an object: %v", row)
			}
			total++
			for key, value := range call {
				if previous, ok := shape.fields[key]; ok && jsonType(previous) != jsonType(value) {
					t.Fatalf("example call key %q has both %s and %s values", key, jsonType(previous), jsonType(value))
				}
				shape.fields[key] = value
				present[key]++
			}
		}
	}
	if total == 0 {
		t.Fatal("UNKNOWN: the github_rate example has no calls to compare")
	}
	for key, count := range present {
		if count < total {
			shape.optional[key] = true
		}
	}
	return shape
}

func (shape githubRateCallShape) exampleForCall(got any) map[string]any {
	fields := maps.Clone(shape.fields)
	call, _ := got.(map[string]any)
	for key := range shape.optional {
		if _, ok := call[key]; !ok {
			delete(fields, key)
		}
	}
	return fields
}

func (shape githubRateCallShape) problems(path string, example, got any, nullable []string) []string {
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
			problems = append(problems, shape.problems(path+"."+key, example[key], value, nullable)...)
		}
		for _, key := range slices.Sorted(maps.Keys(got)) {
			if _, ok := example[key]; !ok {
				problems = append(problems, fmt.Sprintf("%s.%s is no key of the example", path, key))
			}
		}
	case []any:
		isCallArray := strings.HasPrefix(path, "payload.callers[") && strings.HasSuffix(path, "].calls")
		element := exampleElement(example)
		for i, each := range got.([]any) {
			expected := element
			if isCallArray {
				expected = shape.exampleForCall(each)
			}
			problems = append(problems, shape.problems(fmt.Sprintf("%s[%d]", path, i), expected, each, nullable)...)
		}
	}
	return problems
}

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

func holdsEmptyArray(value any) bool {
	switch value := value.(type) {
	case []any:
		return len(value) == 0 || slices.ContainsFunc(value, holdsEmptyArray)
	case map[string]any:
		return slices.ContainsFunc(slices.Collect(maps.Values(value)), holdsEmptyArray)
	}
	return false
}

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
	shape := exampleCallShape(t, example.Payload)
	rule := holdIDRule(t, example.EmbeddedTimes)
	messages := githubRateFixtureMessages(t)
	if len(messages) == 0 {
		t.Fatal("UNKNOWN: the fixtures hold no github_rate message, so the check reads nothing")
	}
	holds := 0
	for _, message := range messages {
		envelope, payload := githubRateShape(t, message.Data)
		problems := append(shape.problems("envelope", example.Envelope, envelope, nil), shape.problems("payload", example.Payload, payload, githubRateNullable)...)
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
	problems := shape.problems("payload", example.Payload, payload, githubRateNullable)
	if !slices.Contains(problems, "payload.leaving is missing") || !slices.Contains(problems, "payload.leave is no key of the example") {
		t.Errorf("control: a payload with leaving renamed leave answers %q, want both keys named", problems)
	}
	envelope["dedupe"] = envelope["dedupe_key"]
	delete(envelope, "dedupe_key")
	if problems := shape.problems("envelope", example.Envelope, envelope, nil); !slices.Contains(problems, "envelope.dedupe_key is missing") {
		t.Errorf("control: an envelope with dedupe_key renamed answers %q, want it named", problems)
	}

	call := map[string]any{"resource": "core", "status_class": "2xx", "count": float64(1)}
	control := maps.Clone(example.Payload)
	control["callers"] = []any{map[string]any{"caller": "outbox", "calls": []any{call}}}
	if problems := shape.problems("payload", example.Payload, control, githubRateNullable); len(problems) != 0 {
		t.Errorf("control: a historical call without a method answers %q, want no problems", problems)
	}
	call["method"] = float64(1)
	const wrongMethodType = "payload.callers[0].calls[0].method is number, the example's is string"
	if problems := shape.problems("payload", example.Payload, control, githubRateNullable); !slices.Equal(problems, []string{wrongMethodType}) {
		t.Errorf("control: a call with a numeric method answers %q, want %q", problems, wrongMethodType)
	} else {
		t.Logf("control rejected a numeric method: %s", wrongMethodType)
	}
}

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
