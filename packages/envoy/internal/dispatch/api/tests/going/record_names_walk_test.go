package going_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/going/question"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
)

const walkedID = "7c1e4a2b-0000-4000-8000-000000000001"

var bareID = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

var namedAlone = map[string]string{
	"POST /api/v2/issues/{key}/close":                "its request_id is the new id of the close request that the write makes, no record that a read holds",
	"PUT /api/v2/results/{id}/state state=retracted": "no read lists a result by its id alone: results stand only under the checks of an issue, GET /api/v2/issues/{key}/checks, and the write names no issue",
	"PUT /api/v2/results/{id}/supersession":          "no read lists a result by its id alone: results stand only under the checks of an issue, GET /api/v2/issues/{key}/checks, and the write names no issue",
}

type walkedWorld struct {
	catalogue goingapi.Catalogue
	mu        sync.Mutex
	asked     []string
}

func (w *walkedWorld) get(_ context.Context, target string) (int, json.RawMessage, string, error) {
	w.mu.Lock()
	w.asked = append(w.asked, target)
	w.mu.Unlock()
	path, _, _ := strings.Cut(target, "?")
	read, values, held := w.catalogue.Match(http.MethodGet, path, nil)
	var schema map[string]any
	if !held || read.Writes() || json.Unmarshal(read.Answer, &schema) != nil {
		return http.StatusNotFound, json.RawMessage(`{"code":"NOT_FOUND"}`), "", nil
	}
	id := walkedID
	if strings.HasSuffix(read.Pattern, "}") {
		id = values[strings.Trim(read.Pattern[strings.LastIndex(read.Pattern, "/")+1:], "{}")]
	}
	members := []string{"id", "key", "session_id", "address"}
	if read.Of != "" {
		segments := strings.Split(read.Of, "/")
		of := strings.Trim(segments[len(segments)-1], "{}")
		if !strings.HasSuffix(read.Pattern, "}") {
			id = walkedSegment(read, of, segments[len(segments)-2])
		}
		members = append(members, of)
	}
	answer, err := json.Marshal(w.instance(schema, "", id, members, true, 0))
	if err != nil {
		return 0, nil, "", err
	}
	return http.StatusOK, answer, `"walked"`, nil
}

func (w *walkedWorld) instance(schema map[string]any, name, id string, members []string, record bool, depth int) any {
	schema = w.catalogue.Schema(schema)
	if depth > 8 {
		return nil
	}
	if all, combined := schema["allOf"].([]any); combined {
		merged := map[string]any{"type": "object", "properties": map[string]any{}}
		for _, part := range all {
			if part, isSchema := part.(map[string]any); isSchema {
				properties, _ := w.catalogue.Schema(part)["properties"].(map[string]any)
				maps.Copy(merged["properties"].(map[string]any), properties)
			}
		}
		return w.instance(merged, name, id, members, record, depth)
	}
	for _, key := range []string{"oneOf", "anyOf"} {
		if options, combined := schema[key].([]any); combined {
			for _, option := range options {
				if option, isSchema := option.(map[string]any); isSchema && !slices.Equal(walkedTypes(w.catalogue.Schema(option)), []string{"null"}) {
					return w.instance(option, name, id, members, record, depth+1)
				}
			}
		}
	}
	if constant, held := schema["const"]; held {
		return constant
	}
	if options, listed := schema["enum"].([]any); listed {
		for _, option := range options {
			if option != nil {
				return option
			}
		}
	}
	kind := ""
	for _, one := range walkedTypes(schema) {
		if one != "null" {
			kind = one
			break
		}
	}
	properties, _ := schema["properties"].(map[string]any)
	if kind == "" && properties != nil {
		kind = "object"
	}
	switch kind {
	case "object":
		object := map[string]any{}
		for _, member := range slices.Sorted(maps.Keys(properties)) {
			if inner, isSchema := properties[member].(map[string]any); isSchema {
				if value := w.instance(inner, member, id, members, false, depth+1); value != nil {
					object[member] = value
				}
			}
		}
		if record {
			for _, member := range members {
				if _, declared := properties[member]; declared {
					object[member] = id
				}
			}
		}
		return object
	case "array":
		items, _ := schema["items"].(map[string]any)
		if items == nil {
			return []any{}
		}
		return []any{w.instance(items, name, id, members, true, depth+1)}
	case "integer", "number":
		if name == "offset" {
			return 0
		}
		return 1
	case "boolean":
		return false
	case "string":
		return walkedText(schema, name)
	}
	return nil
}

func walkedTypes(schema map[string]any) []string {
	switch typed := schema["type"].(type) {
	case string:
		return []string{typed}
	case []any:
		var kinds []string
		for _, one := range typed {
			if one, isText := one.(string); isText {
				kinds = append(kinds, one)
			}
		}
		return kinds
	}
	return nil
}

func walkedText(schema map[string]any, name string) string {
	switch format, _ := schema["format"].(string); format {
	case "date-time":
		return "2027-01-01T09:00:00Z"
	case "date":
		return "2027-01-01"
	case "email":
		return "sam@d.example"
	case "uri", "url":
		return "https://d.example/walked"
	case "uuid":
		return walkedID
	}
	switch name {
	case "issue_key", "issue":
		return "DEMO-7"
	case "project", "project_key":
		return "DEMO"
	}
	return "Words of the " + strings.ReplaceAll(name, "_", " ")
}

func walkedSegment(operation goingapi.Operation, name, before string) string {
	switch {
	case operation.Picks[name] != nil:
		return fmt.Sprint(operation.Picks[name])
	case name == "key" && before == "projects":
		return "DEMO"
	case name == "key":
		return "DEMO-7"
	case name == "email":
		return "sam@d.example"
	case name == "number":
		return "7"
	case name == "owner":
		return "acme"
	case name == "repo":
		return "specs"
	case name == "task":
		return "review"
	}
	return walkedID
}

func (w *walkedWorld) call(operation goingapi.Operation) (goingapi.Call, error) {
	segments := strings.Split(operation.Pattern, "/")
	for at, segment := range segments {
		name, placeholder := strings.CutPrefix(segment, "{")
		if !placeholder {
			continue
		}
		segments[at] = walkedSegment(operation, strings.TrimSuffix(name, "}"), segments[at-1])
	}
	call := goingapi.Call{Method: operation.Method, Path: strings.Join(segments, "/")}
	var schema map[string]any
	if len(operation.Body) == 0 || json.Unmarshal(operation.Body, &schema) != nil {
		return call, nil
	}
	schema = w.catalogue.Schema(schema)
	properties, _ := schema["properties"].(map[string]any)
	required, _ := schema["required"].([]any)
	call.Body = map[string]any{}
	for _, member := range required {
		member, _ := member.(string)
		if inner, isSchema := properties[member].(map[string]any); isSchema {
			call.Body[member] = w.instance(inner, member, walkedID, nil, false, 1)
		}
	}
	for member := range operation.Records {
		if _, declared := properties[member]; declared {
			call.Body[member] = operation.Prefix[member] + walkedID
		}
	}
	maps.Copy(call.Body, operation.Picks)
	call.Body = operation.Sent(call.Body)
	raw, err := call.Raw()
	if err != nil {
		return call, err
	}
	if call, err = goingapi.ParseCall(raw); err != nil {
		return call, err
	}
	_, _, err = w.catalogue.Resolve(call)
	return call, err
}

func (w *walkedWorld) read(_ context.Context, kind, reference string) (json.RawMessage, error) {
	if kind == "project" {
		return json.RawMessage(`{"key":"DEMO","name":"Demo"}`), nil
	}
	return json.RawMessage(`{"key":"` + reference + `","project":"DEMO","title":"Words of the title","status":"todo","priority":2}`), nil
}

func TestEveryWriteRowNamesEachRecordItNamesAndShowsNoBareID(t *testing.T) {
	t.Parallel()
	catalogue, err := api.BuildGoingAPI()
	if err != nil {
		t.Fatalf("build the catalogue of the served /api/v2 table: %v", err)
	}
	world := &walkedWorld{catalogue: catalogue}
	lookups := goingplan.Lookups{
		Person: goingplan.Holder{Kind: "user", ID: "sam@d.example"}, Catalogue: &catalogue, Get: world.get, Read: world.read,
		ListOf: question.ListOf, ReadList: question.ReadList[map[string]any], FindListed: question.FindListed[map[string]any],
	}
	walked, rows := 0, 0
	var bare, unwalked []string
	for _, operation := range catalogue.Operations() {
		if !operation.Writes() {
			continue
		}
		walked++
		call, err := world.call(operation)
		if err != nil {
			unwalked = append(unwalked, fmt.Sprintf("%s: %v", operation.Name, err))
			continue
		}
		arguments, err := call.Raw()
		if err != nil {
			t.Fatal(err)
		}
		shown, err := goingplan.Observe(context.Background(), lookups, goingplan.Row{Tool: agentwire.ToolDispatch, Arguments: arguments})
		if err != nil {
			unwalked = append(unwalked, fmt.Sprintf("%s: %v", operation.Name, err))
			continue
		}
		rows++
		if _, allowed := namedAlone[operation.Name]; !allowed && bareID.MatchString(shown.Says) {
			bare = append(bare, operation.Name+": "+shown.Says)
		}
	}
	for _, row := range bare {
		t.Errorf("a row shows a bare id where it names a record: %s", row)
	}
	for name := range namedAlone {
		if _, held := catalogue.Named(name); !held {
			t.Errorf("%s is allowed a bare id and the catalogue holds no such write", name)
		}
	}
	if walked == 0 || rows == 0 {
		t.Fatalf("the walk built %d rows of %d writes: it read nothing", rows, walked)
	}
	t.Logf("walked %d writes: %d rows, %d not built", walked, rows, len(unwalked))
	for _, one := range unwalked {
		t.Errorf("a write builds no row: %s", one)
	}
}

func TestNoWriteRowReadsAnAddressMadeOfTheWordsThatItWrites(t *testing.T) {
	t.Parallel()
	catalogue, err := api.BuildGoingAPI()
	if err != nil {
		t.Fatalf("build the catalogue of the served /api/v2 table: %v", err)
	}
	world := &walkedWorld{catalogue: catalogue}
	lookups := goingplan.Lookups{
		Person: goingplan.Holder{Kind: "user", ID: "sam@d.example"}, Catalogue: &catalogue, Get: world.get, Read: world.read,
		ListOf: question.ListOf, ReadList: question.ReadList[map[string]any], FindListed: question.FindListed[map[string]any],
	}
	const marker = "Marker sentence of the"
	filled, rows := 0, 0
	var leaked []string
	for _, operation := range catalogue.Operations() {
		var schema map[string]any
		if !operation.Writes() || len(operation.Body) == 0 || json.Unmarshal(operation.Body, &schema) != nil {
			continue
		}
		call, err := world.call(operation)
		if err != nil {
			continue
		}
		if call.Body == nil {
			call.Body = map[string]any{}
		}
		members := operation.Members(call.Body)
		properties, _ := catalogue.Schema(schema)["properties"].(map[string]any)
		var free []string
		for member, inner := range properties {
			inner, _ := inner.(map[string]any)
			inner = catalogue.Schema(inner)
			_, fixed := operation.Picks[member]
			_, named := operation.Records[member]
			if inner == nil || fixed || named || inner["format"] != nil || inner["enum"] != nil || inner["const"] != nil || !slices.Contains(walkedTypes(inner), "string") {
				continue
			}
			members[member] = marker + " " + strings.ReplaceAll(member, "_", " ") + "."
			free = append(free, member)
		}
		if len(free) == 0 {
			continue
		}
		filled++
		arguments, err := call.Raw()
		if err != nil {
			t.Fatal(err)
		}
		world.mu.Lock()
		world.asked = nil
		world.mu.Unlock()
		if _, err := goingplan.Observe(context.Background(), lookups, goingplan.Row{Tool: agentwire.ToolDispatch, Arguments: arguments}); err != nil {
			continue
		}
		rows++
		world.mu.Lock()
		for _, target := range world.asked {
			if read, err := url.QueryUnescape(target); strings.Contains(target, "Marker") || err == nil && strings.Contains(read, marker) {
				leaked = append(leaked, operation.Name+" read "+target)
			}
		}
		world.mu.Unlock()
	}
	for _, read := range leaked {
		t.Errorf("a row read an address made of the words its write sends: %s", read)
	}
	if filled == 0 || rows == 0 {
		t.Fatalf("the walk filled %d writes and built %d rows: it read nothing", filled, rows)
	}
	t.Logf("filled the free text of %d writes, built %d rows", filled, rows)
}
