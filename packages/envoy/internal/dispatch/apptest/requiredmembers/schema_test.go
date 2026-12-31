package requiredmembers

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"iter"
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
	never    string
	doc      []byte
	prepare  func(Operation) (Sample, error)
	callers func(Operation) []Sample
	send     func(Request) (Answer, error)
	serve    func() Send
	unjudged func([]string)
}

func (f stubFixture) Document(context.Context) ([]byte, error) { return f.doc, nil }
func (f stubFixture) NeverSucceeds(Operation) string           { return f.never }
func (f stubFixture) Unjudged(_ Operation, members []string) {
	if f.unjudged != nil {
		f.unjudged(members)
	}
}
func (f stubFixture) Prepare(_ context.Context, op Operation) (Sample, error) {
	return f.prepare(op)
}
func (f stubFixture) Callers(op Operation) iter.Seq[Sample] { return slices.Values(f.callers(op)) }
func (f stubFixture) Serve(_ context.Context, use func(Send) error) error {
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

func TestExerciseNamesTheTwoMembersARequestLacksTogether(t *testing.T) {
	t.Parallel()
	fixture := stubFixture{
		doc: []byte(`{"paths":{"/api/v2/a":{"post":{"requestBody":{"required":true,"content":{"application/json":{"schema":{"type":"object","properties":{"artifact":{"type":"string"},"quote":{"type":"string"},"mark":{"type":"string"}}}}}}}}}}`),
		prepare: func(op Operation) (Sample, error) {
			return Sample{Target: op.Path, Type: "application/json", Body: json.RawMessage(`{"artifact":"1","quote":"hello","mark":"2"}`)}, nil
		},
		send: func(req Request) (Answer, error) {
			var body map[string]any
			if err := json.Unmarshal(req.Sample.Body, &body); err != nil || body["artifact"] == nil || (body["quote"] == nil && body["mark"] == nil) {
				return Answer{Status: http.StatusBadRequest, Reached: true}, nil
			}
			return Answer{Status: http.StatusCreated, Reached: true}, nil
		},
	}
	mismatches, err := Exercise(t.Context(), fixture, func(context.Context, Operation, Answer, Answer) (string, error) { return "", nil })
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, mismatch := range mismatches {
		got = append(got, mismatch.Pointer+" "+mismatch.Problem)
	}
	want := []string{"/body/artifact /body/mark minimal request refused", "/body/artifact /body/quote minimal request refused"}
	if !slices.Equal(got, want) {
		t.Fatalf("mismatches = %q, want %q", got, want)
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
		accepts, stores   bool
		servers, alone    []int
		mismatches        []Mismatch
		problem, unproved string
	}{
		"each is refused": {servers: []int{1, 1, 4}, alone: []int{4}},
		"one is accepted": {accepts: true, servers: []int{1, 1, 2, 2}, alone: []int{2, 2}, mismatches: []Mismatch{{Operation: "POST /api/v2/a", Form: "minimal", Pointer: "/body/id", Problem: "required deletion accepted"}}},
		"a refusal stores its record": {
			stores: true, servers: []int{1, 1, 4}, alone: []int{5},
			problem:  "POST /api/v2/a: minimal: the valid request is answered 409 after 3 refused ones, and 201 on a fresh server",
			unproved: "POST /api/v2/a: no valid request is answered 2xx",
		},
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
			ends := func(run string, mismatches []Mismatch, err error, problem string, want []int) {
				if (err != nil) != (problem != "") || err != nil && !strings.Contains(err.Error(), problem) {
					t.Errorf("%s ends %v, want %q", run, err, problem)
				}
				if !reflect.DeepEqual(mismatches, tc.mismatches) {
					t.Errorf("%s: mismatches = %+v, want %+v", run, mismatches, tc.mismatches)
				}
				var sent []int
				for _, requests := range servers {
					sent = append(sent, *requests)
				}
				if slices.Sort(sent); !slices.Equal(sent, want) {
					t.Errorf("%s: the servers took %v requests, want %v", run, sent, want)
				}
				servers = nil
			}
			mismatches, err := Exercise(t.Context(), fixture, func(context.Context, Operation, Answer, Answer) (string, error) { return "", nil })
			ends("the whole run", mismatches, err, tc.problem, tc.servers)
			operations, err := Read(doc)
			if err != nil {
				t.Fatal(err)
			}
			mismatches, err = ExerciseDeletions(t.Context(), operations, fixture, nil)
			ends("the run of the deletions", mismatches, err, tc.unproved, tc.alone)
			if len(tc.mismatches) > 0 {
				allowed := []string{tc.mismatches[0].String()}
				tc.mismatches = nil
				mismatches, err = ExerciseDeletions(t.Context(), operations, fixture, allowed)
				ends("the run without the listed deletions", mismatches, err, "", []int{3})
			}
		})
	}
}

// A refusal shows that a member is required only where the operation takes a request that has it: the whole admitted
// one, where the handler takes none of the smallest.
func TestAnOperationIsJudgedOnlyWhereItTakesAValidRequest(t *testing.T) {
	t.Parallel()
	doc := []byte(`{"paths":{"/api/v2/a":{"post":{"requestBody":{"required":true,"content":{"application/json":{"schema":{"type":"object","required":["id"],"properties":{"id":{"type":"string"},"note":{"type":"object","required":["text"],"properties":{"text":{"type":"string"},"by":{"type":"string"}}}}}}}}}}}}`)
	same := func(context.Context, Operation, Answer, Answer) (string, error) { return "", nil }
	const listed = "the test makes no record of its kind"
	for name, tc := range map[string]struct {
		handle     func(id, author bool) int
		never      string
		mismatches []Mismatch
		problem    string
	}{
		"only the whole request passes": {handle: func(id, author bool) int {
			switch {
			case !id:
				return http.StatusBadRequest
			case !author:
				return http.StatusForbidden
			}
			return http.StatusCreated
		}},
		"a form is denied before its members are read": {
			handle: func(id, author bool) int {
				switch {
				case !author:
					return http.StatusForbidden
				case !id:
					return http.StatusBadRequest
				}
				return http.StatusCreated
			},
			mismatches: []Mismatch{
				{Operation: "POST /api/v2/a", Form: "minimal", Pointer: "/body/id", Problem: "required deletion answered 403, as its form is"},
				{Operation: "POST /api/v2/a", Form: "present /note", Pointer: "/body/id", Problem: "required deletion answered 403, as its form is"},
			},
		},
		"none passes":               {handle: denyAll, problem: "POST /api/v2/a: no valid request is answered 2xx"},
		"none passes, as is listed": {handle: denyAll, never: listed},
		"one passes that is listed": {handle: func(id, _ bool) int {
			if !id {
				return http.StatusBadRequest
			}
			return http.StatusCreated
		}, never: listed, problem: listed},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fixture := stubFixture{
				doc: doc, never: tc.never,
				prepare: func(op Operation) (Sample, error) {
					return Sample{Target: op.Path, Type: "application/json", Body: json.RawMessage(`{"id":"1","note":{"text":"t","by":"alice"}}`)}, nil
				},
				send: func(req Request) (Answer, error) {
					var body struct {
						ID   *string
						Note *struct{ Text, By *string }
					}
					if err := json.Unmarshal(req.Sample.Body, &body); err != nil || body.Note != nil && body.Note.Text == nil {
						return Answer{Status: http.StatusBadRequest, Reached: true}, nil
					}
					return Answer{Status: tc.handle(body.ID != nil, body.Note != nil && body.Note.By != nil), Reached: true}, nil
				},
			}
			operations, err := Read(doc)
			if err != nil {
				t.Fatal(err)
			}
			for run, exercise := range map[string]func() ([]Mismatch, error){
				"the whole run":            func() ([]Mismatch, error) { return ExerciseOperations(t.Context(), operations, fixture, same) },
				"the run of the deletions": func() ([]Mismatch, error) { return ExerciseDeletions(t.Context(), operations, fixture, nil) },
			} {
				mismatches, err := exercise()
				if (err != nil) != (tc.problem != "") || err != nil && !strings.Contains(err.Error(), tc.problem) {
					t.Errorf("%s ends %v, want %q", run, err, tc.problem)
				}
				if tc.never == "" && !reflect.DeepEqual(mismatches, tc.mismatches) {
					t.Errorf("%s: mismatches = %+v, want %+v", run, mismatches, tc.mismatches)
				}
			}
		})
	}
}

// A shared server proves an operation only by its own answers: it refuses each request that lacks a member and then
// takes a valid one of the same caller. Each other operation is left to servers of its own.
func TestASharedServerProvesAnOperationByItsOwnAnswersAlone(t *testing.T) {
	t.Parallel()
	const body = `{"post":{"requestBody":{"required":true,"content":{"application/json":{"schema":{"type":"object","required":["id"],"properties":{"id":{"type":"string"}}}}}}}}`
	operations, err := Read([]byte(`{"paths":{"/api/v2/admits-bob":` + body + `,"/api/v2/conflicts":` + body + `,"/api/v2/refuses":` + body + `,"/api/v2/takes":` + body + `}}`))
	if err != nil {
		t.Fatal(err)
	}
	sent := 0
	fixture := stubFixture{
		callers: func(op Operation) (samples []Sample) {
			for _, caller := range []string{"alice", "bob"} {
				samples = append(samples, Sample{Target: op.Path, Type: "application/json", Body: json.RawMessage(`{"id":"1"}`), Header: http.Header{"Caller": {caller}}})
			}
			return samples
		},
		send: func(req Request) (Answer, error) {
			sent++
			var given map[string]any
			if err := json.Unmarshal(req.Sample.Body, &given); err != nil {
				return Answer{}, err
			}
			status := http.StatusCreated
			switch {
			case req.Operation.Path == "/api/v2/admits-bob" && req.Sample.Header.Get("Caller") != "bob":
				status = http.StatusForbidden
			case given["id"] == nil && req.Operation.Path != "/api/v2/takes":
				status = http.StatusBadRequest
			case req.Operation.Path == "/api/v2/conflicts":
				status = http.StatusConflict
			}
			return Answer{Status: status, Reached: true}, nil
		},
	}
	for never, want := range map[string][]string{
		"":                       {"/api/v2/conflicts", "/api/v2/takes"},
		"the test lists each one": {"/api/v2/admits-bob", "/api/v2/conflicts", "/api/v2/refuses", "/api/v2/takes"},
	} {
		fixture.never, sent = never, 0
		left, err := ProveTogether(t.Context(), operations, fixture, nil)
		if err != nil {
			t.Fatal(err)
		}
		var paths []string
		for _, operation := range left {
			paths = append(paths, operation.Path)
		}
		if slices.Sort(paths); !slices.Equal(paths, want) || (sent == 0) != (never != "") {
			t.Errorf("listed as %q: %v are left after %d requests, want %v", never, paths, sent, want)
		}
	}
}

// A form that is denied before its members are read shows nothing about them. The whole admitted request may, and a
// member that it shows nothing about either is named.
func TestAMemberThatNoAnswerJudgesIsNamed(t *testing.T) {
	t.Parallel()
	operations, err := Read([]byte(`{"paths":{"/api/v2/a":{"post":{"requestBody":{"required":true,"content":{"application/json":{"schema":{"type":"object","required":["id"],"properties":{"id":{"type":"string"},"note":{"type":"object","required":["text"],"properties":{"text":{"type":"string"},"by":{"type":"string"}}}}}}}}}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		author bool
		want   []string
	}{
		"the whole request judges it": {author: true},
		"no request judges it":        {want: []string{"/body/note/text"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var named []string
			fixture := stubFixture{
				prepare: func(op Operation) (Sample, error) {
					return Sample{Target: op.Path, Type: "application/json", Body: json.RawMessage(`{"id":"1","note":{"text":"t","by":"alice"}}`)}, nil
				},
				send: func(req Request) (Answer, error) {
					var body struct {
						ID   *string
						Note *struct{ Text, By *string }
					}
					status := http.StatusCreated
					switch err := json.Unmarshal(req.Sample.Body, &body); {
					case err != nil || body.ID == nil:
						status = http.StatusBadRequest
					case body.Note != nil && (body.Note.By == nil || !tc.author):
						status = http.StatusForbidden
					case body.Note != nil && body.Note.Text == nil:
						status = http.StatusBadRequest
					}
					return Answer{Status: status, Reached: true}, nil
				},
				unjudged: func(members []string) { named = members },
			}
			mismatches, err := ExerciseOperations(t.Context(), operations, fixture, func(context.Context, Operation, Answer, Answer) (string, error) { return "", nil })
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(named, tc.want) {
				t.Errorf("the members no answer judges = %v, want %v", named, tc.want)
			}
			denied := Mismatch{Operation: "POST /api/v2/a", Form: "present /note", Pointer: "/body/note/text", Problem: "required deletion answered 403, as its form is"}
			if !slices.Contains(mismatches, denied) {
				t.Errorf("mismatches = %+v, want %+v among them", mismatches, denied)
			}
		})
	}
}

func denyAll(bool, bool) int { return http.StatusForbidden }

func TestAWholeRequestKeepsWhatARequestMayLeaveOut(t *testing.T) {
	t.Parallel()
	operations, err := Read([]byte(`{"paths":{"/api/v2/a":{"post":{"parameters":[{"name":"at","in":"query","required":true,"schema":{"type":"string"}},{"name":"by","in":"query","schema":{"type":"string"}}],
		"requestBody":{"required":true,"content":{"application/json":{"schema":{"type":"object","required":["id"],"properties":{"id":{"type":"string"},"skipped":{"type":"string"},
		"parts":{"type":"array","items":{"anyOf":[{"type":"object","required":["name"],"properties":{"name":{"type":"string"}}},{"type":"object","required":["size","unit"],"properties":{"size":{"type":"integer"},"unit":{"type":"string"}}}]}}}}}}}}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	const body = `{"id":"1","parts":[{"size":3,"unit":"kg"},{"name":"lid"}]}`
	whole, err := operations[0].Whole(Sample{Target: "/api/v2/a?at=now&by=alice", Type: "application/json", Body: json.RawMessage(body)})
	if err != nil {
		t.Fatal(err)
	}
	if string(whole.Sample.Body) != body || whole.Sample.Target != "/api/v2/a?at=now&by=alice" {
		t.Errorf("the whole request is %s %s, want the admitted one", whole.Sample.Target, whole.Sample.Body)
	}
	var missing []string
	for _, mutation := range whole.Mutations {
		if mutation.Kind == Missing {
			missing = append(missing, mutation.Pointer)
		}
	}
	if want := []string{"/body", "/body/id", "/body/parts/0/size", "/body/parts/0/unit", "/query/at"}; !slices.Equal(missing, want) {
		t.Errorf("the whole request loses %v, want %v", missing, want)
	}
	if _, err := operations[0].Whole(Sample{Target: "/api/v2/a?at=now", Type: "application/json", Body: json.RawMessage(`{"id":1}`)}); err == nil {
		t.Error("an admitted request that its schema refuses is taken as a whole one")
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
