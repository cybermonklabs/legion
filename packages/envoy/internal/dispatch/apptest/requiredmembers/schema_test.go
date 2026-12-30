package requiredmembers

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
)

func TestOptionalObjectsAndListElementsKeepTheirRequiredMembers(t *testing.T) {
	t.Parallel()
	document := []byte(`{"openapi":"3.1.0","paths":{"/api/v2/asks":{"post":{"operationId":"ask","requestBody":{"content":{"application/json":{"schema":{"type":"object","required":["question"],"properties":{"question":{"type":"string"},"anchor":{"$ref":"#/components/schemas/Anchor"},"options":{"type":"array","items":{"$ref":"#/components/schemas/Anchor"}}}}}}}}}},"components":{"schemas":{"Anchor":{"type":"object","required":["artifact"],"properties":{"artifact":{"type":"string"}}}}}}`)
	operations, err := Read(document)
	if err != nil {
		t.Fatal(err)
	}
	forms, err := operations[0].Forms(Sample{Body: json.RawMessage(`{"question":"Which?","anchor":{"artifact":"spec"},"options":[{"artifact":"notes"}]}`)})
	if err != nil {
		t.Fatal(err)
	}
	var missing []string
	for _, form := range forms {
		for _, mutation := range form.Mutations {
			if mutation.Kind == Missing {
				missing = append(missing, mutation.Pointer)
			}
		}
		if form.Name == "absent body" {
			continue
		}
		var value map[string]any
		if err := json.Unmarshal(form.Sample.Body, &value); err != nil {
			t.Fatal(err)
		}
		if form.Name == "minimal" && !reflect.DeepEqual(value, map[string]any{"question": "Which?"}) {
			t.Fatalf("minimal request = %s, want only question", form.Sample.Body)
		}
	}
	for _, want := range []string{"/body/anchor/artifact", "/body/options/0/artifact"} {
		if !slices.Contains(missing, want) {
			t.Errorf("missing-member requests %q do not name %s", missing, want)
		}
	}
}

func TestEachUnionArmAndRecursiveObjectIsReached(t *testing.T) {
	t.Parallel()
	document := []byte(`{"paths":{"/api/v2/items":{"post":{"operationId":"item","requestBody":{"required":true,"content":{"application/json":{"schema":{"$ref":"#/components/schemas/Node"}}}}}}},"components":{"schemas":{"Node":{"type":"object","required":["kind"],"properties":{"kind":{"type":"string","enum":["node"]},"next":{"$ref":"#/components/schemas/Node"},"choice":{"oneOf":[{"type":"object","required":["left"],"properties":{"left":{"type":"string"}}},{"type":"object","required":["right"],"properties":{"right":{"type":"string"}}}]}}}}}}`)
	operations, err := Read(document)
	if err != nil {
		t.Fatal(err)
	}
	forms, err := operations[0].Forms(Sample{Body: json.RawMessage(`{"kind":"node","choice":{"left":"L"}}`)})
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, form := range forms {
		for _, mutation := range form.Mutations {
			seen[mutation.Pointer] = true
		}
	}
	for _, want := range []string{"/body/next/kind", "/body/choice/left", "/body/choice/right"} {
		if !seen[want] {
			t.Errorf("no request names %s", want)
		}
	}
}

func TestRequiredParametersOverridePathDefaultsWithoutDroppingRequiredness(t *testing.T) {
	t.Parallel()
	operations, err := Read([]byte(`{"paths":{"/api/v2/items/{id}":{"parameters":[{"name":"id","in":"path","required":true,"schema":{"type":"string"}},{"name":"q","in":"query","required":false,"schema":{"type":"string"}}],"get":{"operationId":"get","parameters":[{"name":"q","in":"query","required":true,"schema":{"type":"string"}},{"name":"If-Match","in":"header","required":true,"schema":{"type":"string"}}]}},"/api/v2/path-only/{id}":{"parameters":[{"name":"id","in":"path","required":true,"schema":{"type":"string"}}],"get":{"operationId":"pathOnly"}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(operations) != 2 || operations[0].Path != "/api/v2/items/{id}" || operations[1].Path != "/api/v2/path-only/{id}" {
		t.Fatalf("operations = %v, want both routes that have a required parameter", operations)
	}
	forms, err := operations[0].Forms(Sample{Target: "/api/v2/items/seed?q=needle&optional=ignored"})
	if err != nil {
		t.Fatal(err)
	}
	if forms[0].Sample.Target != "/api/v2/items/seed?q=needle" {
		t.Fatalf("minimal target = %s", forms[0].Sample.Target)
	}
	var pointers []string
	for _, mutation := range forms[0].Mutations {
		pointers = append(pointers, mutation.Pointer)
	}
	if !reflect.DeepEqual(pointers, []string{"/header/If-Match", "/query/q"}) {
		t.Fatalf("parameter deletions = %q, want header and query, never path", pointers)
	}
}

func TestAnUninhabitableRequiredCycleNamesItsSchema(t *testing.T) {
	t.Parallel()
	operations, err := Read([]byte(`{"paths":{"/api/v2/items":{"post":{"requestBody":{"content":{"application/json":{"schema":{"$ref":"#/components/schemas/Loop"}}}}}}},"components":{"schemas":{"Loop":{"type":"object","required":["next"],"properties":{"next":{"$ref":"#/components/schemas/Loop"}}}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := operations[0].Forms(Sample{}); err == nil {
		t.Fatal("a required recursive object with no terminating arm produced a request")
	}
}

func TestPathKeyedUnionPairsEachArmWithItsPathValueAndNamesMinimal(t *testing.T) {
	t.Parallel()
	document := []byte(`{"paths":{"/api/v2/items/{kind}":{"put":{"requestBody":{"required":true,"content":{"application/json":{"schema":{"anyOf":[{"$ref":"#/components/schemas/Alpha"},{"$ref":"#/components/schemas/Beta"}],"x-discriminator":{"in":"path","name":"kind","mapping":{"alpha":"#/components/schemas/Alpha","beta":"#/components/schemas/Beta"}}}}}}}}},"components":{"schemas":{"Alpha":{"type":"object","required":["a"],"properties":{"a":{"type":"string"}}},"Beta":{"type":"object","required":["b"],"properties":{"b":{"type":"integer"}}}}}}`)
	operations, err := Read(document)
	if err != nil {
		t.Fatal(err)
	}
	forms, err := operations[0].Forms(Sample{Target: "/api/v2/items/beta", Body: json.RawMessage(`{"b":7}`)})
	if err != nil {
		t.Fatal(err)
	}
	if len(forms) != 2 || forms[0].Name != "minimal" || forms[0].Sample.Target != "/api/v2/items/beta" {
		t.Fatalf("forms = %+v, want minimal matching seed beta and expanded alpha", forms)
	}
	if forms[1].Sample.Target != "/api/v2/items/alpha" {
		t.Fatalf("second arm target = %s, want /api/v2/items/alpha", forms[1].Sample.Target)
	}
}

func TestUnionArmRejectedByOneOfFailsInsteadOfBeingDropped(t *testing.T) {
	t.Parallel()
	document := []byte(`{"paths":{"/api/v2/ambiguous":{"post":{"requestBody":{"required":true,"content":{"application/json":{"schema":{"oneOf":[{"type":"object","required":["x"],"properties":{"x":{"type":"string"}}},{"type":"object","required":["x"],"properties":{"x":{"type":"string"}}}]}}}}}}}}`)
	operations, err := Read(document)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := operations[0].Forms(Sample{Body: json.RawMessage(`{"x":"a"}`)}); err == nil {
		t.Fatal("ambiguous oneOf arms were dropped instead of returning an error")
	}
}

func TestScalarArrayVariantsAndUniqueItems(t *testing.T) {
	t.Parallel()
	document := []byte(`{"paths":{"/api/v2/tags":{"post":{"requestBody":{"required":true,"content":{"application/json":{"schema":{"type":"object","required":["tags"],"properties":{"tags":{"type":"array","minItems":2,"uniqueItems":true,"items":{"oneOf":[{"const":"a"},{"const":"b"},{"const":"c"}]}}}}}}}}}}}`)
	operations, err := Read(document)
	if err != nil {
		t.Fatal(err)
	}
	forms, err := operations[0].Forms(Sample{Body: json.RawMessage(`{"tags":["a","b"]}`)})
	if err != nil {
		t.Fatal(err)
	}
	var seenCAtIndex1 bool
	for _, form := range forms {
		var body struct {
			Tags []string `json:"tags"`
		}
		if err := json.Unmarshal(form.Sample.Body, &body); err != nil {
			t.Fatal(err)
		}
		if len(body.Tags) != 2 || body.Tags[0] == body.Tags[1] {
			t.Fatalf("uniqueItems violated in %s: %v", form.Name, body.Tags)
		}
		if body.Tags[1] == "c" {
			seenCAtIndex1 = true
		}
	}
	if !seenCAtIndex1 {
		t.Fatal("scalar array variant at index 1 was not placed at index 1")
	}
}

func TestUniqueItemsOfARecursiveUnionDifferInANestedArm(t *testing.T) {
	t.Parallel()
	document := []byte(`{"paths":{"/api/v2/nodes":{"post":{"requestBody":{"required":true,"content":{"application/json":{"schema":{"$ref":"#/components/schemas/Node"}}}}}}},"components":{"schemas":{"Node":{"type":"object","required":["children"],"properties":{"children":{"type":"array","minItems":2,"uniqueItems":true,"items":{"oneOf":[{"$ref":"#/components/schemas/Node"},{"type":"object","required":["links","names"],"properties":{"links":{"type":"array","items":{"$ref":"#/components/schemas/Node"}},"names":{"type":"array","minItems":1,"items":{"oneOf":[{"const":"a"},{"const":"b"}]}}}}]}}}}}}}`)
	operations, err := Read(document)
	if err != nil {
		t.Fatal(err)
	}
	forms, err := operations[0].Forms(Sample{})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"children":[{"children":[{"links":[],"names":["a"]},{"links":[],"names":["b"]}]},{"links":[],"names":["a"]}]}`
	if got := string(forms[0].Sample.Body); forms[0].Name != "minimal" || got != want {
		t.Fatalf("%s request = %s, want minimal %s", forms[0].Name, got, want)
	}
	var missing []string
	for _, mutation := range forms[0].Mutations {
		if mutation.Kind == Missing {
			missing = append(missing, mutation.Pointer)
		}
	}
	for _, member := range []string{"/body/children/0/children/1/names", "/body/children/1/names"} {
		if !slices.Contains(missing, member) {
			t.Errorf("missing-member requests %q do not name %s", missing, member)
		}
	}
}

func TestJSONSeedForMultipartOperationEmitsBinaryFilePart(t *testing.T) {
	t.Parallel()
	document := []byte(`{"paths":{"/api/v2/swatches":{"post":{"requestBody":{"required":true,"content":{"application/json":{"schema":{"type":"object","required":["name"],"properties":{"name":{"type":"string"},"content":{"type":"string"}}}},"multipart/form-data":{"schema":{"type":"object","required":["name","file"],"properties":{"name":{"type":"string"},"file":{"type":"string","format":"binary"}}}}}}}}}}`)
	operations, err := Read(document)
	if err != nil {
		t.Fatal(err)
	}
	var multipartOp Operation
	for _, op := range operations {
		if op.MediaType == "multipart/form-data" {
			multipartOp = op
		}
	}
	forms, err := multipartOp.Forms(Sample{Target: "/api/v2/swatches", Type: "application/json", Body: json.RawMessage(`{"name":"dusk"}`)})
	if err != nil {
		t.Fatal(err)
	}
	_, params, err := mime.ParseMediaType(forms[0].Sample.Type)
	if err != nil {
		t.Fatal(err)
	}
	reader := multipart.NewReader(bytes.NewReader(forms[0].Sample.Body), params["boundary"])
	var gotFile bool
	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if part.FormName() == "file" && part.FileName() != "" {
			gotFile = true
		}
	}
	if !gotFile {
		t.Fatal("binary multipart property was not encoded as a file part when seeded from JSON")
	}
}

type stubFixture struct {
	doc     []byte
	prepare func(Operation) (Sample, error)
	send    func(Request) (Answer, error)
	serve   func() Send
}

func (f stubFixture) Document(context.Context) ([]byte, error) { return f.doc, nil }
func (f stubFixture) Prepare(_ context.Context, op Operation) (Sample, error) {
	return f.prepare(op)
}
func (f stubFixture) Serve(_ context.Context, _ Operation, use func(Send) error) error {
	if f.serve != nil {
		return use(f.serve())
	}
	return use(f.send)
}

func TestExerciseIsolatesResponsibleOmittedMemberAndCollectsAllErrors(t *testing.T) {
	t.Parallel()
	doc := []byte(`{"paths":{"/api/v2/a":{"post":{"requestBody":{"required":true,"content":{"application/json":{"schema":{"type":"object","required":["id"],"properties":{"id":{"type":"string"},"title":{"type":"string"},"notes":{"type":"string"}}}}}}}},"/api/v2/b":{"post":{"requestBody":{"required":true,"content":{"application/json":{"schema":{"type":"object","required":["id"],"properties":{"id":{"type":"string"}}}}}}}}}}`)
	fixture := stubFixture{
		doc: doc,
		prepare: func(op Operation) (Sample, error) {
			if op.Path == "/api/v2/b" {
				return Sample{}, io.ErrUnexpectedEOF
			}
			return Sample{Target: op.Path, Type: "application/json", Body: json.RawMessage(`{"id":"1","title":"hello","notes":"extra"}`)}, nil
		},
		send: func(req Request) (Answer, error) {
			var body map[string]any
			if err := json.Unmarshal(req.Sample.Body, &body); err != nil {
				return Answer{Status: http.StatusBadRequest, Reached: true}, nil
			}
			if body["id"] == nil || body["title"] == nil {
				return Answer{Status: http.StatusBadRequest, Reached: true}, nil
			}
			return Answer{Status: http.StatusCreated, Body: []byte(`{"ok":true}`), Reached: true}, nil
		},
	}
	same := func(_ context.Context, _ Operation, a, b Answer) (string, error) {
		if a.Status != b.Status || !bytes.Equal(a.Body, b.Body) {
			return "differ", nil
		}
		return "", nil
	}
	mismatches, err := Exercise(t.Context(), fixture, same)
	if err == nil || !strings.Contains(err.Error(), "/api/v2/b") {
		t.Fatalf("err = %v, want /api/v2/b failure collected without aborting /api/v2/a", err)
	}
	want := []Mismatch{{Operation: "POST /api/v2/a", Form: "minimal", Pointer: "/body/title", Problem: "minimal request refused"}}
	if !reflect.DeepEqual(mismatches, want) {
		t.Fatalf("mismatches = %+v, want %+v", mismatches, want)
	}
}

func TestAServerErrorIsNoEvidenceThatARequestIsValid(t *testing.T) {
	t.Parallel()
	doc := []byte(`{"paths":{"/api/v2/a":{"post":{"requestBody":{"required":true,"content":{"application/json":{"schema":{"type":"object","required":["id"],"properties":{"id":{"type":"string"}}}}}}}}}}`)
	fixture := stubFixture{
		doc: doc,
		prepare: func(op Operation) (Sample, error) {
			return Sample{Target: op.Path, Type: "application/json", Body: json.RawMessage(`{"id":"1"}`)}, nil
		},
		send: func(Request) (Answer, error) {
			return Answer{Status: http.StatusInternalServerError, Reached: true, Fault: "500 INTERNAL"}, nil
		},
	}
	same := func(context.Context, Operation, Answer, Answer) (string, error) { return "", nil }
	if mismatches, err := Exercise(t.Context(), fixture, same); err == nil || len(mismatches) != 0 {
		t.Fatalf("a baseline server error gave mismatches %v and error %v, want only an error", mismatches, err)
	}
}

// The requests that lack a required member follow one another on one server while it refuses each, and the
// valid one sent last shows that a refusal stored nothing.
func TestRefusedDeletionsShareAServerThatAValidRequestThenProves(t *testing.T) {
	t.Parallel()
	doc := []byte(`{"paths":{"/api/v2/a":{"post":{"requestBody":{"required":true,"content":{"application/json":{"schema":{"type":"object","required":["id","kind"],"properties":{"id":{"type":"string"},"kind":{"type":"string"}}}}}}}}}}`)
	for name, tc := range map[string]struct {
		accepts, stores bool
		servers         []int
		mismatches      []Mismatch
		problem         string
	}{
		"each is refused":             {servers: []int{1, 1, 4}},
		"one is accepted":             {accepts: true, servers: []int{1, 1, 2, 2}, mismatches: []Mismatch{{Operation: "POST /api/v2/a", Form: "minimal", Pointer: "/body/id", Problem: "required deletion accepted"}}},
		"a refusal stores its record": {stores: true, servers: []int{1, 1, 4}, problem: "POST /api/v2/a: minimal: the valid request is answered 409 after 3 refused ones, and 201 on a fresh server"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var counting sync.Mutex
			var servers []*int
			fixture := stubFixture{
				doc: doc,
				prepare: func(op Operation) (Sample, error) {
					return Sample{Target: op.Path, Type: "application/json", Body: json.RawMessage(`{"id":"1","kind":"b"}`)}, nil
				},
				serve: func() Send {
					counting.Lock()
					defer counting.Unlock()
					requests, held := new(int), false
					servers = append(servers, requests)
					return func(req Request) (Answer, error) {
						*requests++
						var body map[string]any
						_ = json.Unmarshal(req.Sample.Body, &body)
						switch {
						case held:
							return Answer{Status: http.StatusConflict, Reached: true}, nil
						case body["id"] == nil && body["kind"] != nil && tc.accepts:
							held = true
							return Answer{Status: http.StatusCreated, Reached: true}, nil
						case body["id"] == nil || body["kind"] == nil:
							return Answer{Status: http.StatusBadRequest, Reached: true}, nil
						case tc.stores && *requests > 1:
							return Answer{Status: http.StatusConflict, Reached: true}, nil
						}
						return Answer{Status: http.StatusCreated, Reached: true}, nil
					}
				},
			}
			mismatches, err := Exercise(t.Context(), fixture, func(context.Context, Operation, Answer, Answer) (string, error) { return "", nil })
			if (err != nil) != (tc.problem != "") || err != nil && !strings.Contains(err.Error(), tc.problem) {
				t.Errorf("the run ends %v, want %q", err, tc.problem)
			}
			if !reflect.DeepEqual(mismatches, tc.mismatches) {
				t.Errorf("mismatches = %+v, want %+v", mismatches, tc.mismatches)
			}
			var sent []int
			for _, requests := range servers {
				sent = append(sent, *requests)
			}
			if slices.Sort(sent); !slices.Equal(sent, tc.servers) {
				t.Errorf("the servers took %v requests, want %v", sent, tc.servers)
			}
		})
	}
}

// A 403 or a 404 comes from the gate or from the handler. A request that is refused for a member it lacks shows
// that the handler read the body, so it judged the denied one too.
func TestADeniedRequestIsJudgedOnlyWhereAnotherShowsThatTheHandlerReadsIt(t *testing.T) {
	t.Parallel()
	doc := []byte(`{"paths":{"/api/v2/a":{"post":{"requestBody":{"required":true,"content":{"application/json":{"schema":{"type":"object","required":["id"],"properties":{"id":{"type":"string"}}}}}}}}}}`)
	same := func(context.Context, Operation, Answer, Answer) (string, error) { return "", nil }
	for name, reads := range map[string]bool{"the handler reads the body": true, "the gate answers every request": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fixture := stubFixture{
				doc: doc,
				prepare: func(op Operation) (Sample, error) {
					return Sample{Target: op.Path, Type: "application/json", Body: json.RawMessage(`{"id":"1"}`)}, nil
				},
				send: func(req Request) (Answer, error) {
					var body map[string]any
					_ = json.Unmarshal(req.Sample.Body, &body)
					if reads && body["id"] == nil {
						return Answer{Status: http.StatusBadRequest, Reached: true}, nil
					}
					return Answer{Status: http.StatusForbidden, Reached: true}, nil
				},
			}
			mismatches, err := Exercise(t.Context(), fixture, same)
			if reads != (err == nil) || reads != (len(mismatches) == 0) {
				t.Errorf("mismatches %v and error %v, want none of either only where the handler reads the body", mismatches, err)
			}
		})
	}
}

func TestAFormTakesTheMembersAndRecordsThatItsSampleNames(t *testing.T) {
	t.Parallel()
	operations, err := Read([]byte(`{"paths":{"/api/v2/marks":{"patch":{"requestBody":{"required":true,"content":{"application/json":{"schema":{"type":"object","required":["mark"],"properties":{
		"writer":{"type":"object","required":["id"],"properties":{"id":{"type":"string"}}},
		"mark":{"oneOf":[{"type":"object","required":["kind","id"],"properties":{"kind":{"const":"issue"},"id":{"type":"string"}}},
			{"type":"object","required":["kind","id"],"properties":{"kind":{"const":"ask"},"id":{"type":"string"}}}]}}}}}}}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	forms, err := operations[0].Forms(Sample{Target: "/api/v2/marks", Type: "application/json", Body: json.RawMessage(`{"mark":{"kind":"issue","id":"ACME-1"}}`),
		Members: map[string]any{"writer": map[string]any{"id": "ses_writer"}}, Kinds: map[string]string{"ask": "ask-1"}})
	if err != nil {
		t.Fatal(err)
	}
	var bodies []string
	for _, form := range forms {
		bodies = append(bodies, string(form.Sample.Body))
	}
	slices.Sort(bodies)
	want := []string{`{"mark":{"id":"ACME-1","kind":"issue"},"writer":{"id":"ses_writer"}}`, `{"mark":{"id":"ACME-1","kind":"issue"}}`, `{"mark":{"id":"ask-1","kind":"ask"}}`}
	if !slices.Equal(bodies, want) {
		t.Errorf("the forms are\n%s\nwant\n%s", strings.Join(bodies, "\n"), strings.Join(want, "\n"))
	}
}
