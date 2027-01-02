package humadoc

import (
	"encoding/json"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/app/humaconfig"
	"github.com/sjawhar/envoy/internal/dispatch/platform/refusalform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type noteInput struct {
	ID     string `path:"id"`
	Format string `query:"format" enum:"text,html"`
}

type newNoteInput struct{ Body newNote }

type moveNoteInput struct {
	ID   string `path:"id"`
	Body any
}

type note struct {
	ID   string   `json:"id"`
	Tags []string `json:"tags"`
	Meta noteMeta `json:"meta"`
}

type noteMeta struct {
	Color string `json:"color"`
}

type newNote struct {
	Title string   `json:"title" required:"true"`
	Meta  noteMeta `json:"meta"`
}

type noteTip struct {
	Tip string `json:"tip"`
}

type archiveNote struct {
	State string `json:"state"`
	Why   string `json:"why"`
}

type reopenNote struct {
	State string `json:"state"`
}

type recipients struct {
	Known bool `json:"known"`
}

type noteOutput struct {
	Status int
	Body   note
}

func init() {
	humaconfig.SetErrors(func(_ huma.Context, status int, message string, _ ...error) huma.StatusError {
		return routing.NewProblem(status, "", message, nil, nil)
	})
}

func testInputs(version int) Inputs {
	set := routing.NewSet("notes", routing.Policy{})
	routing.Declare(set, routing.Operation[noteInput, noteOutput]{
		Huma: huma.Operation{Method: http.MethodGet, Path: "/notes/{id}", Description: "Read a note."},
	})
	routing.Declare(set, routing.Operation[newNoteInput, noteOutput]{
		Huma: huma.Operation{Method: http.MethodPost, Path: "/notes", Description: "Add a note."},
	})
	routing.Declare(set, routing.Operation[moveNoteInput, noteOutput]{
		Huma:   huma.Operation{Method: http.MethodPut, Path: "/notes/{id}/state", Description: "Move a note."},
		Policy: routing.Policy{Versions: routing.OnlyV2, NoSession: true},
		Body:   routing.BodyForm{Kind: routing.BodyStateUnion, Arms: map[string]reflect.Type{"archived": reflect.TypeFor[archiveNote](), "open": reflect.TypeFor[reopenNote]()}},
	})
	answers := [][]routing.ResponseEntry{
		{{Status: http.StatusOK, Bodies: []routing.StatusBody{{Body: note{}}}},
			{Status: http.StatusBadRequest, Bodies: []routing.StatusBody{{Body: routing.QueryKeyUnknownBody{}}}, Plain: true, PlainAt: 1}},
		{{Status: http.StatusCreated, Bodies: []routing.StatusBody{{Body: note{}, Advice: noteTip{}}}, Recipients: true}},
		{{Status: http.StatusOK, Bodies: []routing.StatusBody{{Body: []note{}}}, Recipients: true}},
	}
	inputs := Inputs{
		Names: map[reflect.Type]string{reflect.TypeFor[recipients](): "WriteRecipients"},
		Sets: routing.SchemaSets{
			Requests:        []reflect.Type{reflect.TypeFor[newNote](), reflect.TypeFor[archiveNote](), reflect.TypeFor[reopenNote]()},
			WriteRecipients: reflect.TypeFor[recipients](),
		},
	}
	for index, facts := range servedBefore(set) {
		inputs.Operations = append(inputs.Operations, Operation{Facts: facts, Version: version, Extensions: map[string]any{"x-auth": "any"}, Responses: answers[index]})
	}
	return inputs
}

func servedBefore(set *routing.Set) []routing.OperationFacts {
	operations := set.Operations()
	for index := range operations {
		operations[index].ServedBefore = true
	}
	return operations
}

const (
	sessionParameter = `{"name":"session","in":"query","description":"the session the caller's credential acts for, where that credential proved none; a credential that proved a session is refused a parameter naming another (403 ACTOR_SESSION_MISMATCH)","schema":{"type":"string"}}`
	callerStated     = `"Dispatch-Caller":{"style":"simple","description":"The identity and cut GET /api/v2/me answers for the request's credential, every member but member_kind and admin, as an RFC 9651 Dictionary; absent where no credential resolved.","schema":{"type":"string"}}`
	namesCaller      = `"headers":{` + callerStated + `},`
	defaultRefusal   = `{"description":"A refusal: its code and its message, which every refusal this route does not give a richer body writes (writeError).",` + namesCaller + `"content":{"application/json":{"schema":{"$ref":"#/components/schemas/ErrorBody"}}}}`
)

func TestTheHumaPartStatesEachOperationAsItsFactsSay(t *testing.T) {
	const idParameter = `{"name":"id","in":"path","required":true,"schema":{"type":"string"}}`
	part, err := Build(2, testInputs(2))
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct{ path, method, want string }{
		{"/api/v2/notes/{id}", "get", `{"operationId":"getApiV2NotesById","description":"Read a note.","x-auth":"any",
			"parameters":[` + idParameter + `,{"name":"format","in":"query","schema":{"type":"string","enum":["text","html"]}},` + sessionParameter + `],
			"responses":{
				"200":{"description":"OK",` + namesCaller + `"content":{"application/json":{"schema":{"$ref":"#/components/schemas/Note"}}}},
				"400":{"description":"Bad Request",` + namesCaller + `"content":{"application/json":{"schema":{"anyOf":[{"$ref":"#/components/schemas/QueryKeyUnknownBody"},{"$ref":"#/components/schemas/ErrorBody"}]}}}},
				"default":` + defaultRefusal + `}}`},
		{"/api/v2/notes", "post", `{"operationId":"postApiV2Notes","description":"Add a note.","x-auth":"any",
			"parameters":[` + sessionParameter + `],
			"requestBody":{"required":true,"content":{"application/json":{"schema":{"$ref":"#/components/schemas/NewNote"}}}},
			"responses":{
				"201":{"description":"Created",` + namesCaller + `"content":{"application/json":{"schema":{"$ref":"#/components/schemas/NoteWithNoteTip"}}}},
				"default":` + defaultRefusal + `}}`},
		{"/api/v2/notes/{id}/state", "put", `{"operationId":"putApiV2NotesByIdState","description":"Move a note.","x-auth":"any",
			"parameters":[` + idParameter + `],
			"requestBody":{"required":true,"content":{"application/json":{"schema":{
				"oneOf":[
					{"allOf":[{"$ref":"#/components/schemas/ArchiveNote"},{"type":"object","required":["state"],"properties":{"state":{"enum":["archived"]}}}]},
					{"allOf":[{"$ref":"#/components/schemas/ReopenNote"},{"type":"object","required":["state"],"properties":{"state":{"enum":["open"]}}}]}],
				"discriminator":{"propertyName":"state","mapping":{"archived":"#/components/schemas/ArchiveNote","open":"#/components/schemas/ReopenNote"}}}}}},
			"responses":{
				"200":{"description":"OK",` + namesCaller + `"content":{"application/json":{"schema":{"anyOf":[
					{"type":["array","null"],"items":{"$ref":"#/components/schemas/Note"}},
					{"type":"object","additionalProperties":false,"required":["value"],"properties":{
						"value":{"type":["array","null"],"items":{"$ref":"#/components/schemas/Note"}},
						"write_recipients":{"$ref":"#/components/schemas/WriteRecipients"}}}]}}}},
				"default":` + defaultRefusal + `}}`},
	} {
		requireJSON(t, test.method+" "+test.path, part.Paths[test.path][test.method], test.want)
	}
	if len(part.Paths) != 3 {
		t.Errorf("the /api/v2 part states %d paths, want its 3", len(part.Paths))
	}
	first, err := Build(1, testInputs(1))
	if err != nil {
		t.Fatal(err)
	}
	if _, stated := first.Paths["/api/v1/notes/{id}/state"]; stated || len(first.Paths) != 2 {
		t.Errorf("the /api/v1 part states %d paths, want the 2 of its operations and none of /api/v2's alone", len(first.Paths))
	}
}

func TestTheHumaPartsSchemasKeepTheDocumentsRules(t *testing.T) {
	part, err := Build(2, testInputs(2))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"ErrorBody":           `{"type":"object","additionalProperties":false,"required":["code","error"],"properties":{"code":{"type":"string"},"error":{"type":"string"}}}`,
		"QueryKeyUnknownBody": `{"type":"object","additionalProperties":false,"required":["code","error","key","declared"],"properties":{"code":{"type":"string"},"error":{"type":"string"},"key":{"type":"string"},"declared":{"type":["array","null"],"items":{"type":"string"}}}}`,
		"Note":                `{"type":"object","additionalProperties":false,"required":["id","tags","meta"],"properties":{"id":{"type":"string"},"tags":{"type":["array","null"],"items":{"type":"string"}},"meta":{"$ref":"#/components/schemas/NoteMeta"}}}`,
		"NoteMeta":            `{"type":"object","additionalProperties":false,"required":["color"],"properties":{"color":{"type":"string"}}}`,
		"NoteTip":             `{"type":"object","additionalProperties":false,"required":["tip"],"properties":{"tip":{"type":"string"}}}`,
		"NewNote":             `{"type":"object","required":["title"],"properties":{"title":{"type":"string"},"meta":{"$ref":"#/components/schemas/NoteMeta"}}}`,
		"ArchiveNote":         `{"type":"object","properties":{"state":{"type":"string"},"why":{"type":"string"}}}`,
		"ReopenNote":          `{"type":"object","properties":{"state":{"type":"string"}}}`,
		"WriteRecipients":     `{"description":` + quoted(t, routing.WriteRecipientAnswerDescription) + `,"type":"object","additionalProperties":false,"required":["known"],"properties":{"known":{"type":"boolean"}}}`,
		"NoteWithNoteTip": `{"type":"object","additionalProperties":false,"required":["id","tags","meta"],"properties":{"id":{"type":"string"},"tags":{"type":["array","null"],"items":{"type":"string"}},
			"meta":{"$ref":"#/components/schemas/NoteMeta"},"advice":{"$ref":"#/components/schemas/NoteTip"},"write_recipients":{"$ref":"#/components/schemas/WriteRecipients"}}}`,
	}
	for name, schema := range want {
		if part.Schemas[name] == nil {
			t.Errorf("the part holds no schema %s", name)
			continue
		}
		for _, difference := range routing.ClientShapeDiff(part.Schemas[name], []byte(schema)) {
			t.Errorf("%s%s", name, difference)
		}
	}
	for name := range part.Schemas {
		if want[name] == "" {
			t.Errorf("the part holds a schema %s that no operation states: %s", name, part.Schemas[name])
		}
	}
}

// TestAnAnswerWithNoNameIsStatedInItsOperation has no component to refer to, and the server still adds
// the recipients of a write to it.
func TestAnAnswerWithNoNameIsStatedInItsOperation(t *testing.T) {
	inputs := testInputs(2)
	inputs.Operations = inputs.Operations[:2]
	inputs.Operations[0].Responses = []routing.ResponseEntry{{Status: http.StatusOK, Bodies: []routing.StatusBody{{Body: []struct {
		Meta *noteMeta `json:"meta"`
	}{}}}}}
	inputs.Operations[1].Responses = []routing.ResponseEntry{{Status: http.StatusOK, Bodies: []routing.StatusBody{{Body: struct{}{}}}, Recipients: true}}
	part, err := Build(2, inputs)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct{ path, method, want string }{
		{"/api/v2/notes/{id}", "get", `{"type":["array","null"],"items":{"type":"object","additionalProperties":false,"required":["meta"],"properties":{
			"meta":{"anyOf":[{"$ref":"#/components/schemas/NoteMeta"},{"type":"null"}]}}}}`},
		{"/api/v2/notes", "post", `{"type":"object","additionalProperties":false,"properties":{"write_recipients":{"$ref":"#/components/schemas/WriteRecipients"}}}`},
	} {
		var stated struct {
			Responses map[string]struct {
				Content map[string]struct {
					Schema json.RawMessage `json:"schema"`
				} `json:"content"`
			} `json:"responses"`
		}
		if err := json.Unmarshal(part.Paths[test.path][test.method], &stated); err != nil {
			t.Fatal(err)
		}
		requireJSON(t, "answer of "+test.method+" "+test.path, stated.Responses["200"].Content["application/json"].Schema, test.want)
	}
	for name := range part.Schemas {
		if routing.IsUnnamed(name) {
			t.Errorf("the part holds a component of a struct with no name: %s", name)
		}
	}
}

func quoted(t *testing.T, text string) string {
	t.Helper()
	encoded, err := json.Marshal(text)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func requireJSON(t *testing.T, what string, got json.RawMessage, want string) {
	t.Helper()
	if got == nil {
		t.Errorf("the part states no %s", what)
		return
	}
	var stated, wanted any
	if err := json.Unmarshal(got, &stated); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	if err := json.Unmarshal([]byte(want), &wanted); err != nil {
		t.Fatalf("%s: the wanted JSON: %v", what, err)
	}
	if !reflect.DeepEqual(stated, wanted) {
		t.Errorf("the part states %s as\n%s\nwant\n%s", what, got, want)
	}
}

type exportInput struct {
	Format string `query:"format"`
	Limit  int    `query:"limit" required:"true" min:"1" max:"50"`
}

// TestTheHumaPartStatesWhatTheDecoderLeavesOut states an operation whose own handler parses its
// query, so that a limit has the bounds of its own tags, which the decoder takes from the list
// bounds and refuses on a field; and an upload that takes no JSON body.
func TestTheHumaPartStatesWhatTheDecoderLeavesOut(t *testing.T) {
	set := routing.NewSet("exports", routing.Policy{NoSession: true})
	routing.Declare(set, routing.Operation[exportInput, noteOutput]{
		Huma:   huma.Operation{Method: http.MethodGet, Path: "/exports", Description: "Export."},
		Policy: routing.Policy{Undecoded: true},
	})
	routing.Declare(set, routing.Operation[struct{ File routing.UploadFile }, noteOutput]{
		Huma: huma.Operation{Method: http.MethodPost, Path: "/exports", Description: "Import."},
	})
	inputs := testInputs(2)
	inputs.Operations = nil
	for _, facts := range servedBefore(set) {
		inputs.Operations = append(inputs.Operations, Operation{Facts: facts, Version: 2, Responses: []routing.ResponseEntry{{Status: http.StatusNoContent}}})
	}
	var part Part
	func() {
		defer func() {
			if fault := recover(); fault != nil {
				t.Fatalf("Build panicked: %v", fault)
			}
		}()
		var err error
		if part, err = Build(2, inputs); err != nil {
			t.Fatal(err)
		}
	}()
	var read struct {
		Parameters json.RawMessage `json:"parameters"`
	}
	if err := json.Unmarshal(part.Paths["/api/v2/exports"]["get"], &read); err != nil {
		t.Fatal(err)
	}
	requireJSON(t, "the undecoded query", read.Parameters, `[{"name":"format","in":"query","schema":{"type":"string"}},
		{"name":"limit","in":"query","required":true,"schema":{"type":"integer","minimum":1,"maximum":50}}]`)
	var upload struct {
		Body struct {
			Content map[string]json.RawMessage `json:"content"`
		} `json:"requestBody"`
	}
	if err := json.Unmarshal(part.Paths["/api/v2/exports"]["post"], &upload); err != nil {
		t.Fatal(err)
	}
	if len(upload.Body.Content) != 1 || upload.Body.Content["multipart/form-data"] == nil {
		t.Errorf("the upload states the bodies %s, want multipart/form-data alone", part.Paths["/api/v2/exports"]["post"])
	}
}

// TestTheHumaPartStatesBytesByTheirMediaTypesAlone states an operation that answers bytes and one
// that streams: each media type is stated with no schema, and nothing of the schema or the
// Content-Type header that Huma derives from the output type is left.
func TestTheHumaPartStatesBytesByTheirMediaTypesAlone(t *testing.T) {
	set := routing.NewSet("files", routing.Policy{NoSession: true})
	routing.Declare(set, routing.Operation[struct{}, routing.Raw]{
		Huma: huma.Operation{Method: http.MethodGet, Path: "/files/raw", Description: "Read a file."},
	})
	routing.Declare(set, routing.Operation[struct{}, routing.Stream]{
		Huma: huma.Operation{Method: http.MethodGet, Path: "/files/stream", Description: "Follow a file."},
	})
	inputs := testInputs(2)
	inputs.Operations = nil
	mediaTypes := []string{"application/json", "text/event-stream"}
	for index, facts := range servedBefore(set) {
		inputs.Operations = append(inputs.Operations, Operation{Facts: facts, Version: 2, Responses: []routing.ResponseEntry{
			{Status: http.StatusOK, Description: "The file.", ContentTypes: mediaTypes[index : index+1]},
		}})
	}
	part, err := Build(2, inputs)
	if err != nil {
		t.Fatal(err)
	}
	for index, path := range []string{"/api/v2/files/raw", "/api/v2/files/stream"} {
		var read struct {
			Responses json.RawMessage `json:"responses"`
		}
		if err := json.Unmarshal(part.Paths[path]["get"], &read); err != nil {
			t.Fatal(err)
		}
		requireJSON(t, path, read.Responses, `{"200":{"description":"The file.",`+namesCaller+`"content":{"`+mediaTypes[index]+`":{}}},"default":`+defaultRefusal+`}`)
	}
}

// TestTheHumaPartStatesAnAnswerOfJSONOrEvents: the JSON has the schema of the type that the output names,
// and the event stream beside it has none.
func TestTheHumaPartStatesAnAnswerOfJSONOrEvents(t *testing.T) {
	set := routing.NewSet("drafts", routing.Policy{NoSession: true})
	routing.Declare(set, routing.Operation[struct{}, routing.JSONOrEvents[note]]{
		Huma:    huma.Operation{Method: http.MethodGet, Path: "/drafts", Description: "Read a draft."},
		Answers: routing.AnswerForm{Opaque: "the events of a draft", OpaqueContentTypes: []string{routing.EventStreamType}},
	})
	for reader, facts := range map[string]routing.OperationFacts{"Huma": set.Operations()[0], "the decoder": servedBefore(set)[0]} {
		inputs := testInputs(2)
		inputs.Operations = []Operation{{Facts: facts, Version: 2, Responses: []routing.ResponseEntry{
			{Status: facts.Answers.Status, Bodies: []routing.StatusBody{{Body: facts.Answers.Response}}, ContentTypes: facts.Answers.OpaqueContentTypes},
		}}}
		part, err := Build(2, inputs)
		if err != nil {
			t.Fatal(err)
		}
		var read struct {
			Responses json.RawMessage `json:"responses"`
		}
		if err := json.Unmarshal(part.Paths["/api/v2/drafts"]["get"], &read); err != nil {
			t.Fatal(err)
		}
		requireJSON(t, "the operation that "+reader+" reads", read.Responses, `{"200":{"description":"OK",`+namesCaller+`"content":{
			"application/json":{"schema":{"$ref":"#/components/schemas/Note"}},"text/event-stream":{}}},"default":`+defaultRefusal+`}`)
	}
}

// TestTheDocumentsOwnSchemasFollowTheVersionsRules builds a part whose operations name neither a write's
// recipients nor the plain refusal: the two schemas that the document adds follow the rules of the
// version as every other does, open in /api/v1 with no keyword and closed in /api/v2.
func TestTheDocumentsOwnSchemasFollowTheVersionsRules(t *testing.T) {
	for version, closed := range map[int]string{1: "", 2: `"additionalProperties":false,`} {
		inputs := testInputs(version)
		inputs.Operations = nil
		part, err := Build(version, inputs)
		if err != nil {
			t.Fatal(err)
		}
		for name, members := range map[string]string{
			"WriteRecipients": `"properties":{"known":{"type":"boolean"}},"required":["known"]`,
			"ErrorBody":       `"properties":{"code":{"type":"string"},"error":{"type":"string"}},"required":["code","error"]`,
		} {
			var schema map[string]json.RawMessage
			if err := json.Unmarshal(part.Schemas[name], &schema); err != nil {
				t.Fatal(err)
			}
			delete(schema, "description")
			stated, err := json.Marshal(schema)
			if err != nil {
				t.Fatal(err)
			}
			requireJSON(t, name, stated, `{"type":"object",`+closed+members+`}`)
		}
	}
}

// TestTheHumaPartStatesAKeyedWrite states a write that keeps its answer under a request key: its
// three headers follow the query and precede the session, as the route table's emitter orders them,
// and each refusal, the default one among them, has room for the steps of its invocation. A write
// that keeps none states neither.
func TestTheHumaPartStatesAKeyedWrite(t *testing.T) {
	set := routing.NewSet("keyed", routing.Policy{})
	for _, path := range []string{"/keyed/{id}", "/unkeyed/{id}"} {
		routing.Declare(set, routing.Operation[noteInput, noteOutput]{
			Huma:   huma.Operation{Method: http.MethodPost, Path: path, Description: "Keep a note."},
			Policy: routing.Policy{RequiresRequestKey: path == "/keyed/{id}"},
		})
	}
	inputs := testInputs(2)
	inputs.Operations = nil
	for _, facts := range servedBefore(set) {
		inputs.Operations = append(inputs.Operations, Operation{Facts: facts, Version: 2, Keyed: facts.Policy.RequiresRequestKey, Responses: []routing.ResponseEntry{
			{Status: http.StatusCreated, Bodies: []routing.StatusBody{{Body: note{}}}},
			{Status: http.StatusConflict, Bodies: []routing.StatusBody{{Body: note{}}}, Plain: true, PlainAt: 1},
		}})
	}
	part, err := Build(2, inputs)
	if err != nil {
		t.Fatal(err)
	}
	type schema struct {
		Ref   string   `json:"$ref"`
		AnyOf []schema `json:"anyOf"`
	}
	for _, test := range []struct {
		path, suffix string
		parameters   []string
	}{
		{"/api/v2/keyed/{id}", "WithInvocationSteps", []string{
			"id required", "format", "Idempotency-Key required", "Dispatch-Invocation-Id", "Dispatch-Invocation-Digest", "session",
		}},
		{"/api/v2/unkeyed/{id}", "", []string{"id required", "format", "session"}},
	} {
		var stated struct {
			Parameters []struct {
				Name     string `json:"name"`
				Required bool   `json:"required"`
			} `json:"parameters"`
			Responses map[string]struct {
				Content map[string]struct {
					Schema schema `json:"schema"`
				} `json:"content"`
			} `json:"responses"`
		}
		if err := json.Unmarshal(part.Paths[test.path]["post"], &stated); err != nil {
			t.Fatal(err)
		}
		var parameters []string
		for _, parameter := range stated.Parameters {
			name := parameter.Name
			if parameter.Required {
				name += " required"
			}
			parameters = append(parameters, name)
		}
		if !slices.Equal(parameters, test.parameters) {
			t.Errorf("%s states the parameters %q, want %q", test.path, parameters, test.parameters)
		}
		named := func(name string) schema { return schema{Ref: routing.SchemaPrefix + name} }
		for status, want := range map[string]schema{
			"201":     named("Note"),
			"409":     {AnyOf: []schema{named("Note" + test.suffix), named("ErrorBody" + test.suffix)}},
			"default": named("ErrorBody" + test.suffix),
		} {
			if got := stated.Responses[status].Content["application/json"].Schema; !reflect.DeepEqual(got, want) {
				t.Errorf("%s answers %s with %+v, want %+v", test.path, status, got, want)
			}
		}
	}
	for name, steps := range map[string]bool{"Note": false, "NoteWithInvocationSteps": true, "ErrorBody": false, "ErrorBodyWithInvocationSteps": true} {
		var stated struct {
			Properties map[string]json.RawMessage `json:"properties"`
		}
		if err := json.Unmarshal(part.Schemas[name], &stated); err != nil {
			t.Fatalf("read the schema %s: %v", name, err)
		}
		if _, held := stated.Properties["steps"]; held != steps {
			t.Errorf("the schema %s holds its invocation's steps: %t, want %t", name, held, steps)
		}
	}
}

func TestTheHumaPartStatesRefusalsInTheProblemForm(t *testing.T) {
	set := routing.NewSet("problems", routing.Policy{})
	routing.Declare(set, routing.Operation[struct {
		ID string `path:"id"`
	}, noteOutput]{
		Huma:   huma.Operation{Method: http.MethodPost, Path: "/kept/{id}", Description: "Keep a note."},
		Policy: routing.Policy{RequiresRequestKey: true},
	})
	inputs := testInputs(2)
	inputs.Operations = nil
	for _, facts := range servedBefore(set) {
		inputs.Operations = append(inputs.Operations, Operation{Facts: facts, Version: 2, Keyed: true, Form: refusalform.V2Problem, Responses: []routing.ResponseEntry{
			{Status: http.StatusCreated, Bodies: []routing.StatusBody{{Body: note{}}}},
			{Status: http.StatusConflict, Bodies: []routing.StatusBody{{Body: noteTip{}}}, Plain: true, PlainAt: 1},
		}})
	}
	part, err := Build(2, inputs)
	if err != nil {
		t.Fatal(err)
	}
	var stated struct {
		Responses map[string]struct {
			Content json.RawMessage `json:"content"`
		} `json:"responses"`
	}
	if err := json.Unmarshal(part.Paths["/api/v2/kept/{id}"]["post"], &stated); err != nil {
		t.Fatal(err)
	}
	for status, want := range map[string]string{
		"201": `{"application/json":{"schema":{"$ref":"#/components/schemas/Note"}},"application/problem+json":{"schema":{"$ref":"#/components/schemas/Problem"}}}`,
		"409": `{"application/problem+json":{"schema":{"anyOf":[
			{"$ref":"#/components/schemas/NoteTipProblemWithInvocationSteps"},{"$ref":"#/components/schemas/ProblemWithInvocationSteps"}]}}}`,
		"default": `{"application/problem+json":{"schema":{"$ref":"#/components/schemas/ProblemWithInvocationSteps"}}}`,
	} {
		requireJSON(t, "the content of "+status, stated.Responses[status].Content, want)
	}
	for name, want := range map[string][]string{
		"NoteTipProblem":                    {"detail", "status", "tip", "title", "type"},
		"NoteTipProblemWithInvocationSteps": {"detail", "invocation_steps", "status", "tip", "title", "type"},
	} {
		var schema struct {
			Properties map[string]json.RawMessage `json:"properties"`
		}
		if err := json.Unmarshal(part.Schemas[name], &schema); err != nil {
			t.Fatalf("read the schema %s: %v", name, err)
		}
		if got := slices.Sorted(maps.Keys(schema.Properties)); !slices.Equal(got, want) {
			t.Errorf("the schema %s holds %q, want %q", name, got, want)
		}
	}
}

// TestTheHumaPartStatesAnAnswersHeaders states an answer's headers as the route table's emitter
// does, with the style that its library writes on each.
func TestTheHumaPartStatesAnAnswersHeaders(t *testing.T) {
	set := routing.NewSet("lines", routing.Policy{NoSession: true})
	routing.Declare(set, routing.Operation[struct{}, noteOutput]{
		Huma: huma.Operation{Method: http.MethodGet, Path: "/lines", Description: "Read lines."},
	})
	inputs := testInputs(2)
	inputs.Operations = []Operation{{Facts: set.Operations()[0], Version: 2, Responses: []routing.ResponseEntry{
		{Status: http.StatusOK, Bodies: []routing.StatusBody{{Body: note{}}}, Headers: map[string]string{"X-Validity-Ms": "Remaining authority."}},
	}}}
	part, err := Build(2, inputs)
	if err != nil {
		t.Fatal(err)
	}
	var read struct {
		Responses map[string]json.RawMessage `json:"responses"`
	}
	if err := json.Unmarshal(part.Paths["/api/v2/lines"]["get"], &read); err != nil {
		t.Fatal(err)
	}
	requireJSON(t, "the answer", read.Responses["200"], `{"description":"OK",
		"headers":{`+callerStated+`,"X-Validity-Ms":{"description":"Remaining authority.","style":"simple","schema":{"type":"string"}}},
		"content":{"application/json":{"schema":{"$ref":"#/components/schemas/Note"}}}}`)
}

func TestTheJoinedDocumentKeepsExplicitSchemasForEachRequestMediaType(t *testing.T) {
	set := routing.NewSet("uploads", routing.Policy{})
	explicit := &huma.RequestBody{Content: map[string]*huma.MediaType{
		"application/json": {Schema: &huma.Schema{
			Type: huma.TypeObject, Required: []string{"content"},
			Properties: map[string]*huma.Schema{"content": {Type: huma.TypeString}},
		}},
		"multipart/form-data": {Schema: &huma.Schema{
			Type: huma.TypeObject,
			Properties: map[string]*huma.Schema{
				"content": {Type: huma.TypeString},
				"file":    {Type: huma.TypeString, Format: "binary"},
			},
			AnyOf: []*huma.Schema{{Required: []string{"content"}}, {Required: []string{"file"}}},
		}},
	}}
	for _, path := range []string{"/explicit", "/partial", "/generated"} {
		op := routing.Operation[struct {
			Body newNote
			File routing.UploadFile
		}, noteOutput]{Huma: huma.Operation{Method: http.MethodPost, Path: path, Description: "Upload a note."}}
		if path == "/explicit" {
			op.Huma.RequestBody = explicit
		}
		if path == "/partial" {
			op.Huma.RequestBody = &huma.RequestBody{Content: map[string]*huma.MediaType{
				"multipart/form-data": explicit.Content["multipart/form-data"],
			}}
		}
		routing.Declare(set, op)
	}
	inputs := testInputs(2)
	inputs.Operations = nil
	for _, facts := range servedBefore(set) {
		inputs.Operations = append(inputs.Operations, Operation{Facts: facts, Version: 2, Responses: []routing.ResponseEntry{{Status: http.StatusNoContent}}})
	}
	part, err := Build(2, inputs)
	if err != nil {
		t.Fatal(err)
	}
	joined, err := Join([]byte(`{"openapi":"3.1.0","paths":{},"components":{"schemas":{}}}`), part, nil)
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		Paths map[string]map[string]struct {
			Body struct {
				Required bool `json:"required"`
				Content  map[string]struct {
					Schema json.RawMessage `json:"schema"`
				} `json:"content"`
			} `json:"requestBody"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(joined, &document); err != nil {
		t.Fatal(err)
	}
	const multipartSchema = `{"type":"object","properties":{"content":{"type":"string"},"file":{"type":"string","format":"binary","contentMediaType":"application/octet-stream"}},
		"anyOf":[{"required":["content"]},{"required":["file"]}]}`
	for _, path := range []string{"/api/v2/explicit", "/api/v2/partial", "/api/v2/generated"} {
		body := document.Paths[path]["post"].Body
		if !body.Required || len(body.Content) != 2 {
			t.Errorf("%s states required %t and %d media types, want a required body with JSON and multipart", path, body.Required, len(body.Content))
		}
		jsonSchema := `{"$ref":"#/components/schemas/NewNote"}`
		if path == "/api/v2/explicit" {
			jsonSchema = `{"type":"object","required":["content"],"properties":{"content":{"type":"string"}}}`
		}
		requireJSON(t, path+" JSON", body.Content["application/json"].Schema, jsonSchema)
		if path != "/api/v2/generated" {
			requireJSON(t, path+" multipart", body.Content["multipart/form-data"].Schema, multipartSchema)
			continue
		}
		var generated struct {
			Required   json.RawMessage            `json:"required"`
			Properties map[string]json.RawMessage `json:"properties"`
		}
		if err := json.Unmarshal(body.Content["multipart/form-data"].Schema, &generated); err != nil {
			t.Fatal(err)
		}
		requireJSON(t, "generated multipart requirement", generated.Required, `["file"]`)
		requireJSON(t, "generated multipart file", generated.Properties["file"],
			`{"type":"string","format":"binary","description":"the uploaded bytes; its kind is read from them, whatever the part declares"}`)
	}
}

type PageOfNotes struct {
	Limit  int                      `query:"limit" minimum:"1" maximum:"100" default:"20" doc:"How many notes."`
	Issue  routing.Optional[string] `query:"issue" allowEmptyValue:"true"`
	Labels []string                 `query:"labels"`
	Names  []string                 `query:"name,explode"`
	Color  string                   `query:"color" closedset:"humadoc-colors"`
}

// TestTheHumaPartStatesAnOperationThatHumaReads states one operation for Huma's reader and for the
// decoder: both give a key its type, its bounds and its values, and where the decoder reads, the document
// says no more than it did of the route before.
func TestTheHumaPartStatesAnOperationThatHumaReads(t *testing.T) {
	routing.ClosedSets["humadoc-colors"] = []string{"red", "blue"}
	t.Cleanup(func() { delete(routing.ClosedSets, "humadoc-colors") })
	set := routing.NewSet("pages", routing.Policy{List: routing.ListBounds{Default: 20, Max: 100}})
	routing.Declare(set, routing.Operation[struct {
		routing.Chain
		ID string `path:"id"`
		PageOfNotes
		IfMatch routing.Optional[string] `header:"If-Match"`
		Body    newNote
	}, noteOutput]{Huma: huma.Operation{Method: http.MethodPost, Path: "/pages/{id}", Description: "Page notes."}})
	for name, decodes := range map[string]bool{"Huma": false, "the decoder": true} {
		inputs := testInputs(2)
		facts := set.Operations()[0]
		facts.ServedBefore = decodes
		inputs.Operations = []Operation{{Facts: facts, Version: 2, Responses: []routing.ResponseEntry{{Status: http.StatusNoContent}}}}
		part, err := Build(2, inputs)
		if err != nil {
			t.Fatal(err)
		}
		var stated struct {
			Parameters []json.RawMessage `json:"parameters"`
			Body       json.RawMessage   `json:"requestBody"`
		}
		if err := json.Unmarshal(part.Paths["/api/v2/pages/{id}"]["post"], &stated); err != nil {
			t.Fatal(err)
		}
		want := map[string]string{
			"id":       `{"name":"id","in":"path","required":true,"schema":{"type":"string"}}`,
			"limit":    `{"name":"limit","in":"query","description":"How many notes.","schema":{"type":"integer","minimum":1,"maximum":100,"default":20}}`,
			"issue":    `{"name":"issue","in":"query","allowEmptyValue":true,"schema":{"type":"string"}}`,
			"labels":   `{"name":"labels","in":"query","explode":false,"x-comma-list":true,"schema":{"type":"array","items":{"type":"string"}}}`,
			"name":     `{"name":"name","in":"query","schema":{"type":"array","items":{"type":"string"}}}`,
			"color":    `{"name":"color","in":"query","schema":{"type":"string","enum":["red","blue"]}}`,
			"If-Match": `{"name":"If-Match","in":"header","schema":{"type":"string"}}`,
			"session":  sessionParameter,
		}
		if decodes {
			want["limit"] = `{"name":"limit","in":"query","schema":{"type":"integer","minimum":1,"maximum":100,"default":20}}`
			want["issue"] = `{"name":"issue","in":"query","schema":{"type":"string"}}`
			want["labels"] = `{"name":"labels","in":"query","x-comma-list":true,"schema":{"type":"array","items":{"type":"string"}}}`
			delete(want, "If-Match")
		}
		for _, parameter := range stated.Parameters {
			var read struct{ Name string }
			if err := json.Unmarshal(parameter, &read); err != nil {
				t.Fatal(err)
			}
			if want[read.Name] == "" {
				t.Errorf("%s: the operation states %s, which it does not take or states twice", name, parameter)
				continue
			}
			requireJSON(t, name+" parameter "+read.Name, parameter, want[read.Name])
			delete(want, read.Name)
		}
		if len(want) != 0 {
			t.Errorf("%s: the operation states no %v", name, slices.Sorted(maps.Keys(want)))
		}
		requireJSON(t, name+" body", stated.Body, `{"required":true,"content":{"application/json":{"schema":{"$ref":"#/components/schemas/NewNote"}}}}`)
	}
}

type ownedNotesQuery struct {
	Issue   routing.Optional[string] `query:"issue" doc:"An issue key."`
	Project routing.Optional[string] `query:"project"`
	Slug    routing.Optional[string] `query:"slug"`
}

type ownedNoteInput struct{ Body ownedNoteBody }

type ownedNoteBody struct {
	Issue *string `json:"issue"`
	Agent *string `json:"agent"`
}

type placedNoteInput struct {
	Body struct {
		Issue string `json:"issue" required:"true"`
		Text  string `json:"text" required:"true"`
	}
}

// TestTheHumaPartStatesOneOwnerOfSeveralKinds states operations whose policy names owner keys: each
// key's parameter says how many of them a request names, and a body's schema allows one of them beside its
// other members.
func TestTheHumaPartStatesOneOwnerOfSeveralKinds(t *testing.T) {
	set := routing.NewSet("notes", routing.Policy{NoSession: true})
	inQuery := routing.OwnerKeys{In: routing.PartQuery, Keys: []routing.OwnerKey{{Name: "issue", Of: routing.ProjectPathIssue}, {Name: "project", Of: routing.ProjectPathProject}}}
	inBody := routing.OwnerKeys{In: routing.PartBody, Keys: []routing.OwnerKey{{Name: "issue", Of: routing.ProjectPathIssue}, {Name: "agent", Of: routing.ProjectPathSession}}}
	orNone := inBody
	orNone.OrNone = true
	routing.Declare(set, routing.Operation[ownedNotesQuery, noteOutput]{
		Huma:   huma.Operation{Method: http.MethodGet, Path: "/owned-notes", Description: "Read notes."},
		Policy: routing.Policy{Versions: routing.OnlyV2, Owner: inQuery},
	})
	routing.Declare(set, routing.Operation[ownedNoteInput, noteOutput]{
		Huma:   huma.Operation{Method: http.MethodPost, Path: "/owned-notes", Description: "Add a note."},
		Policy: routing.Policy{Versions: routing.OnlyV2, Owner: inBody},
	})
	routing.Declare(set, routing.Operation[ownedNoteInput, noteOutput]{
		Huma:   huma.Operation{Method: http.MethodPut, Path: "/owned-notes", Description: "Keep a note."},
		Policy: routing.Policy{Versions: routing.OnlyV2, Owner: orNone},
	})
	oneInQuery, oneInBody := inQuery, inBody
	oneInQuery.Keys, oneInBody.Keys = inQuery.Keys[:1], inBody.Keys[:1]
	routing.Declare(set, routing.Operation[ownedNotesQuery, noteOutput]{
		Huma:   huma.Operation{Method: http.MethodGet, Path: "/issue-notes", Description: "Read an issue's notes."},
		Policy: routing.Policy{Versions: routing.OnlyV2, Owner: oneInQuery},
	})
	routing.Declare(set, routing.Operation[ownedNoteInput, noteOutput]{
		Huma:   huma.Operation{Method: http.MethodPost, Path: "/issue-notes", Description: "Add an issue's note."},
		Policy: routing.Policy{Versions: routing.OnlyV2, Owner: oneInBody},
	})
	routing.Declare(set, routing.Operation[placedNoteInput, noteOutput]{
		Huma:   huma.Operation{Method: http.MethodPost, Path: "/placed-notes", Description: "Add a note whose type has no name."},
		Policy: routing.Policy{Versions: routing.OnlyV2, Owner: oneInBody},
	})
	inputs := testInputs(2)
	inputs.Operations = nil
	for _, facts := range set.Operations() {
		inputs.Operations = append(inputs.Operations, Operation{Facts: facts, Version: 2, Responses: []routing.ResponseEntry{{Status: http.StatusNoContent}}})
	}
	part, err := Build(2, inputs)
	if err != nil {
		t.Fatal(err)
	}
	type stated struct {
		Parameters json.RawMessage `json:"parameters"`
		Body       struct {
			Content map[string]struct {
				Schema json.RawMessage `json:"schema"`
			} `json:"content"`
		} `json:"requestBody"`
	}
	read := func(path, method string) (operation stated) {
		if err := json.Unmarshal(part.Paths["/api/v2/"+path][method], &operation); err != nil {
			t.Fatal(err)
		}
		return operation
	}
	get, post, put := read("owned-notes", "get"), read("owned-notes", "post"), read("owned-notes", "put")
	requireJSON(t, "the parameters", get.Parameters, `[
		{"name":"issue","in":"query","description":"An issue key. A request names exactly one of issue, project.","schema":{"type":"string"}},
		{"name":"project","in":"query","description":"A request names exactly one of issue, project.","schema":{"type":"string"}},
		{"name":"slug","in":"query","schema":{"type":"string"}}]`)
	requireJSON(t, "the body", post.Body.Content["application/json"].Schema,
		`{"$ref":"#/components/schemas/OwnedNoteBody","oneOf":[{"required":["issue"],"properties":{"issue":{"type":"string"}}},{"required":["agent"],"properties":{"agent":{"type":"string"}}}]}`)
	requireJSON(t, "the body that may name no owner", put.Body.Content["application/json"].Schema,
		`{"$ref":"#/components/schemas/OwnedNoteBody","oneOf":[{"required":["issue"],"properties":{"issue":{"type":"string"}}},{"required":["agent"],"properties":{"agent":{"type":"string"}}},{"not":{"anyOf":[{"required":["issue"],"properties":{"issue":{"type":"string"}}},{"required":["agent"],"properties":{"agent":{"type":"string"}}}]}}]}`)
	get, post = read("issue-notes", "get"), read("issue-notes", "post")
	requireJSON(t, "its parameter beside the filters", get.Parameters, `[
		{"name":"issue","in":"query","required":true,"description":"An issue key.","schema":{"type":"string"}},
		{"name":"project","in":"query","schema":{"type":"string"}},
		{"name":"slug","in":"query","schema":{"type":"string"}}]`)
	requireJSON(t, "the body with one key alone", post.Body.Content["application/json"].Schema,
		`{"$ref":"#/components/schemas/OwnedNoteBody","oneOf":[{"required":["issue"],"properties":{"issue":{"type":"string"}}}]}`)
	var placed struct {
		Ref        string                     `json:"$ref"`
		Required   []string                   `json:"required"`
		Properties map[string]json.RawMessage `json:"properties"`
		OneOf      json.RawMessage            `json:"oneOf"`
	}
	if err := json.Unmarshal(read("placed-notes", "post").Body.Content["application/json"].Schema, &placed); err != nil {
		t.Fatal(err)
	}
	if members := slices.Sorted(maps.Keys(placed.Properties)); placed.Ref != "" || !slices.Equal(members, []string{"issue", "text"}) || !slices.Equal(placed.Required, members) {
		t.Errorf("a body whose type has no name states the members %v and requires %v (reference %q), want issue and text in both", members, placed.Required, placed.Ref)
	}
	requireJSON(t, "its owner key", placed.OneOf, `[{"required":["issue"],"properties":{"issue":{"type":"string"}}}]`)
}
