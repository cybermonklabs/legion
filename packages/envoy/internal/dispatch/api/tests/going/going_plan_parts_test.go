//go:build testhooks

package going_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
)

const partSecret = "SECRET-"

// The class of each part of a plan, by its JSON path: a shape part holds no words of a source and a
// lost reader reads it as it is; a words part is hidden whole from that reader; a placed part keeps
// only the strings its route's schema fixes (going.RowWithoutWords).
const (
	partShape  = "shape"
	partWords  = "words"
	partPlaced = "placed"
)

var rowParts = map[string]string{
	"run": partShape, "plan": partShape, "mode": partShape, "state": partShape, "version": partShape,
	"summary": partWords, "titles": partWords,
	"rows.row": partShape, "rows.tool": partShape, "rows.class": partShape, "rows.state": partShape,
	"rows.needs": partShape, "rows.created": partShape, "rows.item": partShape, "rows.issue": partShape,
	"rows.fields": partShape, "rows.undoable": partShape, "rows.editable": partShape, "rows.also": partShape,
	"rows.unchanged": partShape, "rows.leaves": partShape, "rows.delivered.outcome": partShape, "rows.delivered.count": partShape, "rows.retry": partShape, "rows.outcome_unknown": partShape, "rows.changed_since_approval": partShape, "rows.tries": partShape,
	"rows.review.outcome": partShape, "rows.review.reason": partShape, "rows.review.needs_row": partShape,
	"rows.claim.kind": partShape, "rows.claim.id": partShape,
	"rows.values.in": partShape, "rows.values.name": partShape, "rows.values.label": partShape, "rows.values.type": partShape,
	"rows.values.allowed": partShape, "rows.values.editable": partShape, "rows.values.head": partShape, "rows.source.field": partShape,
	"rows.arguments": partPlaced, "rows.before": partPlaced, "rows.after": partPlaced, "rows.values.value": partPlaced, "rows.was": partPlaced,
	"rows.reason": partWords, "rows.says": partWords, "rows.values.shown": partWords, "rows.source.record": partWords, "rows.source.words": partWords,
	"rows.document.version": partShape, "rows.document.delete_count": partShape, "rows.document.token": partWords, "rows.document.text": partWords,
}

var rawJSON = reflect.TypeFor[json.RawMessage]()

func planParts(kind reflect.Type, at string, into map[string]bool) {
	for kind.Kind() == reflect.Pointer || kind.Kind() == reflect.Slice && kind != rawJSON {
		kind = kind.Elem()
	}
	if kind.Kind() != reflect.Struct {
		into[at] = true
		return
	}
	for index := range kind.NumField() {
		field := kind.Field(index)
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		switch {
		case !field.IsExported() || name == "-":
		case field.Anonymous && name == "":
			planParts(field.Type, at, into)
		default:
			if name == "" {
				name = field.Name
			}
			planParts(field.Type, strings.TrimPrefix(at+"."+name, "."), into)
		}
	}
}

func fillPart(value reflect.Value, at string) {
	switch value.Kind() {
	case reflect.String:
		value.SetString(partSecret + at)
	case reflect.Int, reflect.Int64:
		value.SetInt(7)
	case reflect.Bool:
		value.SetBool(true)
	case reflect.Pointer:
		value.Set(reflect.New(value.Type().Elem()))
		fillPart(value.Elem(), at)
	case reflect.Map:
		value.Set(reflect.MakeMap(value.Type()))
		key, member := reflect.New(value.Type().Key()).Elem(), reflect.New(value.Type().Elem()).Elem()
		fillPart(key, at)
		fillPart(member, at)
		value.SetMapIndex(key, member)
	case reflect.Interface:
		value.Set(reflect.ValueOf(partSecret + at))
	case reflect.Slice:
		if value.Type() == rawJSON {
			value.SetBytes([]byte(fmt.Sprintf(`{"words":%q}`, partSecret+at)))
			return
		}
		value.Set(reflect.MakeSlice(value.Type(), 1, 1))
		fillPart(value.Index(0), at)
	case reflect.Struct:
		for index := range value.NumField() {
			field := value.Type().Field(index)
			name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
			switch {
			case !field.IsExported() || name == "-":
			case field.Anonymous && name == "":
				fillPart(value.Field(index), at)
			default:
				fillPart(value.Field(index), strings.TrimPrefix(at+"."+name, "."))
			}
		}
	}
}

func partsAt(value any, path []string) []any {
	if len(path) == 0 {
		return []any{value}
	}
	switch typed := value.(type) {
	case []any:
		var found []any
		for _, each := range typed {
			found = append(found, partsAt(each, path)...)
		}
		return found
	case map[string]any:
		if member, held := typed[path[0]]; held {
			return partsAt(member, path[1:])
		}
	}
	return nil
}

func planJSON(t *testing.T, plan *goingplan.Plan) any {
	t.Helper()
	encoded, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	var decoded any
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	return decoded
}

func TestEveryPartOfAPlanIsClassedAndALostReaderSeesItAsItsClassSays(t *testing.T) {
	t.Parallel()
	catalogue, err := api.BuildGoingAPIForTest(servedV2Routes())
	if err != nil {
		t.Fatal(err)
	}
	parts := rowParts
	walked := map[string]bool{}
	planParts(reflect.TypeFor[goingplan.Plan](), "", walked)
	if len(walked) < 20 {
		t.Fatalf("the walk of the plan's type found %d parts, want every part of a plan and its rows: %v", len(walked), walked)
	}
	for _, path := range slices.Sorted(maps.Keys(walked)) {
		if _, classed := parts[path]; !classed {
			t.Errorf("the part %s of a plan is in no class: say whether it can hold words", path)
		}
	}
	for _, path := range slices.Sorted(maps.Keys(parts)) {
		if !walked[path] {
			t.Errorf("the class of %s names no part of a plan", path)
		}
	}
	var plan goingplan.Plan
	fillPart(reflect.ValueOf(&plan).Elem(), "")
	call, err := goingapi.Call{Method: http.MethodPatch, Path: "/api/v2/issues/FERRY-1", Body: map[string]any{"title": partSecret + "rows.arguments"}}.Raw()
	if err != nil {
		t.Fatal(err)
	}
	if _, _, held := catalogue.Match(http.MethodPatch, "/api/v2/issues/FERRY-1", map[string]any{"title": "x"}); !held {
		t.Fatal("control: the catalogue holds no PATCH /api/v2/issues/{key}")
	}
	row := &plan.Rows[0]
	row.Tool, row.Arguments = agentwire.ToolDispatch, call
	row.Before = json.RawMessage(`{"title":"` + partSecret + `rows.before","version":7}`)
	row.After = json.RawMessage(`{"title":"` + partSecret + `rows.after","version":7}`)
	row.Values = []goingapi.Value{
		{In: "path", Name: "key", Value: json.RawMessage(`"FERRY-1"`), Type: "string"},
		{In: "body", Name: "title", Value: json.RawMessage(`"` + partSecret + `rows.values.value"`), Shown: partSecret + "rows.values.shown", Label: "title", Type: "string", Allowed: []any{partSecret + "rows.values.allowed"}, Editable: true},
	}
	held, bare := planJSON(t, &plan), planJSON(t, going.PlanWithoutWords(catalogue, &plan))
	kept := map[string]string{"rows.arguments": `"/api/v2/issues/FERRY-1"`, "rows.before": `"version":7`, "rows.after": `"version":7`, "rows.values.value": `"FERRY-1"`}
	hidden, shown := 0, 0
	for _, path := range slices.Sorted(maps.Keys(parts)) {
		at := strings.Split(path, ".")
		before, err := json.Marshal(partsAt(held, at))
		if err != nil {
			t.Fatal(err)
		}
		after, err := json.Marshal(partsAt(bare, at))
		if err != nil {
			t.Fatal(err)
		}
		switch parts[path] {
		case partShape:
			if string(before) != string(after) {
				t.Errorf("the shape %s changed from %s to %s", path, before, after)
			} else if string(before) != "null" {
				shown++
			}
		default:
			if !strings.Contains(string(before), partSecret) {
				t.Errorf("control: the filled plan holds no words at %s: %s", path, before)
				continue
			}
			if strings.Contains(string(after), partSecret) {
				t.Errorf("a reader who lost a source still reads the words at %s: %s", path, after)
				continue
			}
			hidden++
			if want, placed := kept[path]; placed && parts[path] == partPlaced && !strings.Contains(string(after), want) {
				t.Errorf("the placed part %s lost %s, which its route fixes: %s", path, want, after)
			}
		}
	}
	if hidden == 0 || shown == 0 {
		t.Errorf("the plan hid %d parts and kept %d, want at least one of each", hidden, shown)
	}
	if says := going.PlanWithoutWords(catalogue, &plan).Rows[0].Says; !strings.Contains(says, "FERRY-1") || !strings.Contains(says, going.GoingWordsHiddenForTest) {
		t.Errorf("the row says %q to a reader who lost a source, want what it changes said again without its words", says)
	}
}

func TestALostReaderOfAMessageRowReadsNeitherItsReadersNameNorItsMessageInItsHead(t *testing.T) {
	t.Parallel()
	catalogue, err := api.BuildGoingAPIForTest(servedV2Routes())
	if err != nil {
		t.Fatal(err)
	}
	const reader, message = "Tester of the hidden page", partSecret + "message"
	call := goingapi.Call{Method: http.MethodPost, Path: "/api/v2/issues/DEMO-18/messages",
		Body: map[string]any{"body": message, "delivery": "steer", "target": "session:session-tester-01"}}
	operation, path, held := catalogue.Match(call.Method, call.Path, call.Body)
	if !held || operation.Heading == "" {
		t.Fatalf("control: the catalogue holds no headed message route for %s: %+v", call.Path, operation)
	}
	values := catalogue.Values(operation, call, path, nil)
	for at := range values {
		if values[at].Name == "target" {
			values[at].Shown = "“" + reader + "”"
		}
	}
	raw, err := call.Raw()
	if err != nil {
		t.Fatal(err)
	}
	row := goingplan.Row{Tool: agentwire.ToolDispatch, Arguments: raw}
	row.Values, row.Says = values, goingapi.Said(operation, values)
	if !strings.Contains(row.Says, reader) || !strings.Contains(row.Says, message) || !strings.HasPrefix(row.Says, "Message to") {
		t.Fatalf("control: the row says %q to its reader, want its head with the reader's name and the message", row.Says)
	}
	says := going.RowWithoutWords(catalogue, row).Says
	for _, words := range []string{reader, message, "session-tester-01"} {
		if strings.Contains(says, words) {
			t.Errorf("a reader who lost a source reads %q in the row's head: %q", words, says)
		}
	}
	if !strings.Contains(says, going.GoingWordsHiddenForTest) {
		t.Errorf("the row says %q to a reader who lost a source, want it to say that its words are hidden", says)
	}
}

func TestWhatARowCallsItsRecordIsAmongTheWordsJudgedForItsReader(t *testing.T) {
	t.Parallel()
	row := goingplan.Row{Observation: goingplan.Observation{Values: []goingapi.Value{
		{In: "path", Name: "id", Value: json.RawMessage(`"5f0d"`), Shown: "the spec of LANTERN-7"},
	}}}
	words, err := going.GoingRowWords([]goingplan.Row{row})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(words, func(said going.GoingSaid) bool { return strings.Contains(said.Words, "LANTERN-7") }) {
		t.Errorf("the words judged for a reader of the row are %+v, want the issue that the row's document is called by", words)
	}
}

func fillFromSchema(catalogue goingapi.Catalogue, schema map[string]any, at string, depth int) any {
	if schema == nil || depth > 12 {
		return nil
	}
	schema = catalogue.Schema(schema)
	for _, key := range []string{"anyOf", "oneOf"} {
		if options, held := schema[key].([]any); held {
			for _, option := range options {
				if sub, isSchema := option.(map[string]any); isSchema && !slices.Equal(schemaKinds(catalogue.Schema(sub)), []string{"null"}) {
					return fillFromSchema(catalogue, sub, at, depth+1)
				}
			}
			return nil
		}
	}
	if all, held := schema["allOf"].([]any); held {
		merged := map[string]any{}
		for _, part := range all {
			if sub, isSchema := part.(map[string]any); isSchema {
				if object, isObject := fillFromSchema(catalogue, sub, at, depth+1).(map[string]any); isObject {
					maps.Copy(merged, object)
				}
			}
		}
		return merged
	}
	if fixed, held := schema["const"]; held {
		return fixed
	}
	if listed, held := schema["enum"].([]any); held {
		for _, option := range listed {
			if option != nil {
				return option
			}
		}
		return nil
	}
	kinds := slices.DeleteFunc(schemaKinds(schema), func(kind string) bool { return kind == "null" })
	kind := "string"
	switch {
	case len(kinds) != 0:
		kind = kinds[0]
	case schema["properties"] != nil:
		kind = "object"
	case schema["items"] != nil:
		kind = "array"
	}
	switch kind {
	case "integer", "number":
		return json.Number("7")
	case "boolean":
		return true
	case "array":
		item, _ := schema["items"].(map[string]any)
		return []any{fillFromSchema(catalogue, item, at+"[]", depth+1)}
	case "object":
		object := map[string]any{}
		properties, _ := schema["properties"].(map[string]any)
		for name, member := range properties {
			if sub, isSchema := member.(map[string]any); isSchema {
				object[name] = fillFromSchema(catalogue, sub, at+"."+name, depth+1)
			}
		}
		return object
	}
	switch format, _ := schema["format"].(string); format {
	case "date":
		return "2026-12-31"
	case "date-time":
		return "2026-12-31T00:00:00Z"
	case "uuid":
		return "0b7c2a62-0f8e-4d0b-9a57-2f3c1d9e8a10"
	case "email":
		return "ana@example.com"
	}
	return partSecret + at
}

func schemaKinds(schema map[string]any) []string {
	switch typed := schema["type"].(type) {
	case string:
		return []string{typed}
	case []any:
		var kinds []string
		for _, kind := range typed {
			if name, isText := kind.(string); isText {
				kinds = append(kinds, name)
			}
		}
		return kinds
	}
	return nil
}

func TestEveryWriteOfTheCatalogueShowsALostReaderOnlyWhatItsSchemaFixes(t *testing.T) {
	t.Parallel()
	catalogue, err := api.BuildGoingAPIForTest(servedV2Routes())
	if err != nil {
		t.Fatal(err)
	}
	writes, secrets, fixed, made := 0, 0, 0, 0
	for _, operation := range catalogue.Operations() {
		if !operation.Writes() {
			continue
		}
		writes++
		path := map[string]string{}
		for _, part := range strings.Split(operation.Pattern, "/") {
			if name, placed := strings.CutPrefix(part, "{"); placed {
				path[strings.TrimSuffix(name, "}")] = "ID7"
			}
		}
		target, err := goingapi.Path(operation.Pattern, path)
		if err != nil {
			t.Fatal(err)
		}
		var schema map[string]any
		_ = json.Unmarshal(operation.Body, &schema)
		body, _ := fillFromSchema(catalogue, schema, "body", 0).(map[string]any)
		if body == nil {
			body = map[string]any{}
		}
		maps.Copy(body, operation.Picks)
		for member := range operation.Records {
			body[member] = "record-7"
		}
		for _, member := range operation.People {
			body[member] = "ana@example.com"
		}
		matched, _, held := catalogue.Match(operation.Method, target, body)
		if !held || matched.Name != operation.Name {
			t.Errorf("%s: the filled call %s %s matches %q, want the operation itself", operation.Name, operation.Method, target, matched.Name)
			continue
		}
		call := goingapi.Call{Method: operation.Method, Path: target, Body: body}
		arguments, err := call.Raw()
		if err != nil {
			t.Fatal(err)
		}
		after, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		values := catalogue.Values(operation, call, path, nil)
		row := goingplan.Row{Tool: agentwire.ToolDispatch, Arguments: arguments, Observation: goingplan.Observation{
			Item: target, Before: json.RawMessage("null"), After: after, Values: values, Says: goingapi.Said(operation, values)}}
		shown, err := json.Marshal(going.RowWithoutWords(catalogue, row))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(arguments), partSecret) {
			secrets++
		}
		if strings.Contains(string(shown), partSecret) {
			t.Errorf("%s: a reader who lost a source reads words of the row: %s", operation.Name, shown)
		}
		if operation.Kept == goingapi.KeptMade {
			if spec, isText := body["spec"].(string); !isText || !strings.HasPrefix(spec, partSecret) {
				t.Errorf("%s: the filled new issue holds the spec %v, want words a reader who lost a source must not read", operation.Name, body["spec"])
			}
			made++
		}
		bare, err := goingapi.ParseCall(going.RowWithoutWords(catalogue, row).Arguments)
		if err != nil || bare.Method != operation.Method || bare.Path != target {
			t.Errorf("%s: the bare call is %+v (%v), want its method and path kept", operation.Name, bare, err)
		}
		for member, value := range body {
			if text, isText := value.(string); isText && !strings.HasPrefix(text, partSecret) && bare.Body[member] == text {
				fixed++
			}
		}
	}
	if writes == 0 || secrets == 0 || fixed == 0 || made == 0 {
		t.Errorf("the walk saw %d writes, %d with words, %d fixed values kept and %d new issues; want some of each", writes, secrets, fixed, made)
	}
	t.Logf("%d writes walked, %d with words, %d fixed top-level values kept, %d new issues with a spec", writes, secrets, fixed, made)
}
