package humadoc

import (
	"encoding/json"
	"net/http"
	"reflect"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/app/humaconfig"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type noteQuery struct {
	Format string `query:"format" enum:"text,html"`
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

func testInputs() Inputs {
	set := routing.NewSet("notes", routing.Policy{})
	routing.Declare(set, routing.Operation[routing.In[noteQuery, struct{}], noteOutput]{
		Huma:  huma.Operation{Method: http.MethodGet, Path: "/notes/{id}", Description: "Read a note."},
		Query: noteQuery{},
	})
	routing.Declare(set, routing.Operation[routing.In[struct{}, newNote], noteOutput]{
		Huma: huma.Operation{Method: http.MethodPost, Path: "/notes", Description: "Add a note."},
		Body: routing.RequestBody{Kind: routing.BodyJSON, Type: newNote{}},
	})
	routing.Declare(set, routing.Operation[routing.In[struct{}, any], noteOutput]{
		Huma:   huma.Operation{Method: http.MethodPut, Path: "/notes/{id}/state", Description: "Move a note."},
		Policy: routing.Policy{Versions: routing.OnlyV2, NoSession: true},
		Body:   routing.RequestBody{Kind: routing.BodyStateUnion, Arms: map[string]any{"archived": archiveNote{}, "open": reopenNote{}}},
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
			RequestOnly:     []reflect.Type{reflect.TypeFor[newNote](), reflect.TypeFor[archiveNote](), reflect.TypeFor[reopenNote]()},
			WriteRecipients: reflect.TypeFor[recipients](),
		},
	}
	for index, facts := range set.Operations() {
		inputs.Operations = append(inputs.Operations, Operation{Facts: facts, Extensions: map[string]any{"x-auth": "any"}, Responses: answers[index]})
	}
	return inputs
}

const (
	sessionParameter = `{"name":"session","in":"query","description":"the session the caller's credential acts for, where that credential proved none; a credential that proved a session is refused a parameter naming another (403 ACTOR_SESSION_MISMATCH)","schema":{"type":"string"}}`
	defaultRefusal   = `{"description":"A refusal: its code and its message, which every refusal this route does not give a richer body writes (writeError).","content":{"application/json":{"schema":{"$ref":"#/components/schemas/ErrorBody"}}}}`
)

func TestTheHumaPartStatesEachOperationAsItsFactsSay(t *testing.T) {
	const idParameter = `{"name":"id","in":"path","required":true,"schema":{"type":"string"}}`
	part, err := Build(2, testInputs())
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct{ path, method, want string }{
		{"/api/v2/notes/{id}", "get", `{"operationId":"getApiV2NotesById","description":"Read a note.","x-auth":"any",
			"parameters":[` + idParameter + `,{"name":"format","in":"query","schema":{"type":"string","enum":["text","html"]}},` + sessionParameter + `],
			"responses":{
				"200":{"description":"OK","content":{"application/json":{"schema":{"$ref":"#/components/schemas/Note"}}}},
				"400":{"description":"Bad Request","content":{"application/json":{"schema":{"anyOf":[{"$ref":"#/components/schemas/QueryKeyUnknownBody"},{"$ref":"#/components/schemas/ErrorBody"}]}}}},
				"default":` + defaultRefusal + `}}`},
		{"/api/v2/notes", "post", `{"operationId":"postApiV2Notes","description":"Add a note.","x-auth":"any",
			"parameters":[` + sessionParameter + `],
			"requestBody":{"required":true,"content":{"application/json":{"schema":{"$ref":"#/components/schemas/NewNote"}}}},
			"responses":{
				"201":{"description":"Created","content":{"application/json":{"schema":{"$ref":"#/components/schemas/NoteWithNoteTip"}}}},
				"default":` + defaultRefusal + `}}`},
		{"/api/v2/notes/{id}/state", "put", `{"operationId":"putApiV2NotesByIdState","description":"Move a note.","x-auth":"any",
			"parameters":[` + idParameter + `],
			"requestBody":{"required":true,"content":{"application/json":{"schema":{
				"oneOf":[
					{"allOf":[{"$ref":"#/components/schemas/ArchiveNote"},{"type":"object","required":["state"],"properties":{"state":{"enum":["archived"]}}}]},
					{"allOf":[{"$ref":"#/components/schemas/ReopenNote"},{"type":"object","required":["state"],"properties":{"state":{"enum":["open"]}}}]}],
				"discriminator":{"propertyName":"state","mapping":{"archived":"#/components/schemas/ArchiveNote","open":"#/components/schemas/ReopenNote"}}}}}},
			"responses":{
				"200":{"description":"OK","content":{"application/json":{"schema":{"anyOf":[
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
	first, err := Build(1, testInputs())
	if err != nil {
		t.Fatal(err)
	}
	if _, stated := first.Paths["/api/v1/notes/{id}/state"]; stated || len(first.Paths) != 2 {
		t.Errorf("the /api/v1 part states %d paths, want the 2 of its operations and none of /api/v2's alone", len(first.Paths))
	}
}

func TestTheHumaPartsSchemasKeepTodaysRules(t *testing.T) {
	part, err := Build(2, testInputs())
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
	inputs := testInputs()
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

type exportQuery struct {
	Format string `query:"format"`
	Limit  int    `query:"limit" required:"true" min:"1" max:"50"`
}

// TestTheHumaPartStatesWhatTheDecoderLeavesOut states an operation whose own handler parses its
// query, so that a limit has the bounds of its own tags, which the decoder takes from the list
// bounds and refuses on a field; and an upload that takes no JSON body.
func TestTheHumaPartStatesWhatTheDecoderLeavesOut(t *testing.T) {
	set := routing.NewSet("exports", routing.Policy{NoSession: true})
	routing.Declare(set, routing.Operation[struct{}, noteOutput]{
		Huma:   huma.Operation{Method: http.MethodGet, Path: "/exports", Description: "Export."},
		Policy: routing.Policy{Undecoded: true},
		Query:  exportQuery{},
	})
	routing.Declare(set, routing.Operation[struct{}, noteOutput]{
		Huma: huma.Operation{Method: http.MethodPost, Path: "/exports", Description: "Import."},
		Body: routing.RequestBody{Kind: routing.BodyUpload},
	})
	inputs := testInputs()
	inputs.Operations = nil
	for _, facts := range set.Operations() {
		inputs.Operations = append(inputs.Operations, Operation{Facts: facts, Responses: []routing.ResponseEntry{{Status: http.StatusNoContent}}})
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
	routing.Declare(set, routing.Operation[routing.In[struct{}, struct{}], routing.Raw]{
		Huma: huma.Operation{Method: http.MethodGet, Path: "/files/raw", Description: "Read a file."},
	})
	routing.Declare(set, routing.Operation[routing.In[struct{}, struct{}], routing.Stream]{
		Huma: huma.Operation{Method: http.MethodGet, Path: "/files/stream", Description: "Follow a file."},
	})
	inputs := testInputs()
	inputs.Operations = nil
	mediaTypes := []string{"application/json", "text/event-stream"}
	for index, facts := range set.Operations() {
		inputs.Operations = append(inputs.Operations, Operation{Facts: facts, Responses: []routing.ResponseEntry{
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
		requireJSON(t, path, read.Responses, `{"200":{"description":"The file.","content":{"`+mediaTypes[index]+`":{}}},"default":`+defaultRefusal+`}`)
	}
}

// TestTheDocumentsOwnSchemasKeepTodaysRules builds a part whose operations name neither a write's
// recipients nor the plain refusal: the two schemas that the document adds follow the rules of the
// version as every other does, open in /api/v1 with no keyword and closed in /api/v2.
func TestTheDocumentsOwnSchemasKeepTodaysRules(t *testing.T) {
	for version, closed := range map[int]string{1: "", 2: `"additionalProperties":false,`} {
		inputs := testInputs()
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

// TestTheHumaPartStatesAnAnswersHeaders states an answer's headers as today's document does, with
// the style that the old emitter's library writes on each.
func TestTheHumaPartStatesAnAnswersHeaders(t *testing.T) {
	set := routing.NewSet("lines", routing.Policy{NoSession: true})
	routing.Declare(set, routing.Operation[routing.In[struct{}, struct{}], noteOutput]{
		Huma: huma.Operation{Method: http.MethodGet, Path: "/lines", Description: "Read lines."},
	})
	inputs := testInputs()
	inputs.Operations = []Operation{{Facts: set.Operations()[0], Responses: []routing.ResponseEntry{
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
		"headers":{"X-Validity-Ms":{"description":"Remaining authority.","style":"simple","schema":{"type":"string"}}},
		"content":{"application/json":{"schema":{"$ref":"#/components/schemas/Note"}}}}`)
}
