//go:build testhooks

package routes_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestEachDocumentDescriptionSaysTheBuildWritesIt(t *testing.T) {
	const sentence = "Edit those, never this document: the build writes it, and git does not track it."
	const v2Opening = "Read the OpenAPI 3.1 document of this server's mounted /api/v2 routes. " +
		"It lists no test hook in any build: dispatchd-test's hooks are in the test hooks' own document alone. " +
		"With x-dispatch-invocations false, the response matches the v2 build output byte for byte."
	files, err := testserver.RenderedOpenAPI()
	if err != nil {
		t.Fatalf("RenderOpenAPI: %v", err)
	}
	var names []string
	for _, file := range files {
		names = append(names, file.Name)
		var document struct {
			Info struct {
				Description string `json:"description"`
			} `json:"info"`
			Paths map[string]map[string]struct {
				Description string `json:"description"`
			} `json:"paths"`
		}
		if err := json.Unmarshal(file.Bytes, &document); err != nil {
			t.Fatalf("read the emitted %s document: %v", file.Name, err)
		}
		if got := strings.Count(document.Info.Description, sentence); got != 1 {
			t.Errorf("the %s document's info.description contains the build sentence %d times, want 1", file.Name, got)
		}
		for _, obsolete := range []string{"it is committed", "entries committed", "committed entries", "--check"} {
			if strings.Contains(document.Info.Description, obsolete) {
				t.Errorf("the %s document's info.description contains the obsolete clause %q", file.Name, obsolete)
			}
		}
		if file.Name == api.OpenAPIV2Document {
			description := document.Paths[requestkit.OpenAPIV2Path]["get"].Description
			if !strings.HasPrefix(description, v2Opening+" ") || strings.Count(description, v2Opening) != 1 {
				t.Error("GET /api/v2/openapi description does not begin with the build output wording exactly once")
			}
			if strings.Contains(description, "committed entries") {
				t.Error(`GET /api/v2/openapi description contains the obsolete clause "committed entries"`)
			}
		}
	}
	if !slices.Equal(names, api.OpenAPIDocuments) {
		t.Errorf("the testhooks build renders the documents %v, want %v", names, api.OpenAPIDocuments)
	}
}

// Every reference resolves to a schema the document declares. An unresolved one is a type a
// generator renders as `unknown` or refuses outright, and nothing else in the pipeline would say
// which reference it was.
// If this test fails because it is brittle, delete it.
func TestOpenAPIDocumentDeclaresEverySchemaItReferences(t *testing.T) {
	t.Parallel()
	testserver.EachOpenAPIDocument(t, func(t *testing.T, tree any, document apitest.OpenAPIDocumentForTest) {
		references := map[string]bool{}
		apitest.WalkOpenAPI(tree, "", func(_ string, node map[string]any) {
			if reference, isString := node["$ref"].(string); isString {
				references[reference] = true
			}
		})
		if len(references) == 0 {
			t.Fatal("the document holds no reference at all, so this test would pass on an empty document")
		}
		var unresolved []string
		for reference := range references {
			name, inComponents := strings.CutPrefix(reference, "#/components/schemas/")
			if !inComponents {
				unresolved = append(unresolved, reference+": not a component schema reference")
				continue
			}
			if _, declared := document.Components.Schemas[name]; !declared {
				unresolved = append(unresolved, reference+": no such schema")
			}
		}
		sort.Strings(unresolved)
		if len(unresolved) > 0 {
			t.Fatalf("references the document does not declare:\n\t%s", strings.Join(unresolved, "\n\t"))
		}
	})
}

func TestEveryOperationHasAnIDAndDeclaresItsPathParameters(t *testing.T) {
	t.Parallel()
	slot := regexp.MustCompile(`\{([^{}]+)\}`)
	testserver.EachOpenAPIDocument(t, func(t *testing.T, _ any, document apitest.OpenAPIDocumentForTest) {
		slots := 0
		for path, item := range document.Paths {
			for method, operation := range item {
				name := strings.ToUpper(method) + " " + path
				if operation.ID == "" {
					t.Errorf("%s has no operationId", name)
				}
				declared := map[string]bool{}
				for _, parameter := range operation.Parameters {
					key := parameter.In + " " + parameter.Name
					if declared[key] || parameter.Name == "" {
						t.Errorf("%s: repeated or unnamed parameter %q", name, key)
					}
					declared[key] = true
				}
				for _, found := range slot.FindAllStringSubmatch(path, -1) {
					slots++
					if !declared["path "+found[1]] {
						t.Errorf("%s declares no path parameter %s", name, found[1])
					}
				}
			}
		}
		if slots == 0 {
			t.Fatal("no path of the document has a parameter, so this test proves nothing")
		}
	})
}

// A status that answers a richer refusal (routeShape.Refusals) is answered with writeError's plain
// body too, by the same handler: an issue PATCH answers 409 ISSUE_CHANGED and ISSUE_CLOSED beside
// 409 FOREIGN_CHILD_OPEN. The default answer covers only the statuses the document does not name,
// so such a status must name the plain body itself, beside the rich one, and must not require a
// body to match exactly one of them, since the rich body carries code and error as well.
// If this test fails because it is brittle, delete it.
func TestARefusalStatusAlsoAnswersThePlainErrorBody(t *testing.T) {
	t.Parallel()
	files, err := testserver.RenderedOpenAPI()
	if err != nil {
		t.Fatalf("RenderOpenAPI: %v", err)
	}
	routes := api.ServerRoutesForTest(api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{TestHooks: core.TestHooks{Enabled: true}}}))
	for _, file := range files {
		t.Run(file.Name, func(t *testing.T) {
			read, err := jsonschema.UnmarshalJSON(bytes.NewReader(file.Bytes))
			if err != nil {
				t.Fatal(err)
			}
			document := read.(map[string]any)
			compiler := jsonschema.NewCompiler()
			compiler.DefaultDraft(jsonschema.Draft2020)
			location := "https://example.com/plain-refusals/" + file.Name + ".json"
			if err := compiler.AddResource(location, document); err != nil {
				t.Fatal(err)
			}
			contract := &testserver.TourContract{Location: location, Document: document, Compiler: compiler, Compiled: map[string]*jsonschema.Schema{}}
			checked := 0
			for _, route := range routes {
				if testserver.OpenAPIDocumentOf(route) != file.Name {
					continue
				}
				for _, refusal := range core.ApiRouteRichRefusalsForTest(route, route.Shape) {
					checked++
					status := fmt.Sprint(refusal.Status)
					mediaType, plain := "application/json", []byte(`{"code":"REFUSED","error":"The request was refused."}`)
					if core.ApiRouteRefusalFormForTest(route) == apirefusal.V2Problem {
						mediaType = apirefusal.ProblemContentType
						if plain, err = apirefusal.ProblemOf("REFUSED", "Refused", refusal.Status, plain); err != nil {
							t.Fatal(err)
						}
					}
					schema, err := contract.CompileAt("paths", route.Pattern, strings.ToLower(route.Method),
						"responses", status, "content", mediaType, "schema")
					if err != nil {
						t.Fatal(err)
					}
					var body map[string]any
					if err := json.Unmarshal(plain, &body); err != nil {
						t.Fatal(err)
					}
					if err := schema.Validate(body); err != nil {
						t.Errorf("%s %s %s rejects a plain refusal: %v", route.Method, route.Pattern, status, err)
					}
					body["error"] = float64(1)
					if err := schema.Validate(body); err == nil {
						t.Errorf("%s %s %s accepts a non-string refusal message", route.Method, route.Pattern, status)
					}
					if _, plainOnly := refusal.Body.(apirefusal.ErrorBody); plainOnly {
						continue
					}
					answered := apitest.OpenAPIAt(document, "paths", route.Pattern, strings.ToLower(route.Method), "responses", status, "content", mediaType, "schema")
					if refs := openAPIAnyOfRefs(answered); len(refs) < 2 {
						t.Errorf("%s %s %s answers %v, want an anyOf that holds its rich refusal beside the plain one", route.Method, route.Pattern, status, answered)
					}
				}
			}
			if checked == 0 {
				t.Fatal("no route declares a refusal, so this test read nothing")
			}
			if file.Name != api.OpenAPIV1Document {
				return
			}
			conflict := openAPIAnyOfRefs(apitest.OpenAPIAt(document, "paths", "/api/v1/issues/{key}", "patch", "responses", "409", "content", "application/json", "schema"))
			for _, want := range []string{api.SchemaPrefix + "ForeignChildOpenError", api.SchemaPrefix + "ErrorBody"} {
				if !slices.Contains(conflict, want) {
					t.Errorf("PATCH /api/v1/issues/{key} answers 409 with %v, which does not name %s", conflict, want)
				}
			}
		})
	}
}

// A route the decoder reads, at /api/v2 and at a both-version row's /api/v1 path alike, answers its
// refusal of an undeclared query key at 400 (QueryKeyUnknownBody), and its handler answers plain
// refusals at 400 too: the commits row's 400 STEP_INPUT and INVALID_JSON at both of its paths. The
// default answer covers only the statuses the document does not name, so each operation whose 400
// names QueryKeyUnknownBody names ErrorBody beside it, in an anyOf, since the rich body carries
// code and error as well. An operation that answers problems names the problem of each.
// If this test fails because it is brittle, delete it.
func TestAnUndeclaredQueryKeyStatusAlsoAnswersThePlainErrorBody(t *testing.T) {
	t.Parallel()
	forms := []struct{ mediaType, unknown, plain string }{
		{"application/json", "QueryKeyUnknownBody", "ErrorBody"},
		{apirefusal.ProblemContentType, "QueryKeyUnknownBodyProblem", "Problem"},
		{apirefusal.ProblemContentType, "QueryKeyUnknownBodyProblemWithInvocationSteps", "ProblemWithInvocationSteps"},
	}
	testserver.EachOpenAPIVersion(t, func(t *testing.T, version core.ApiVersionForTest) {
		tree, _ := testserver.ReadOpenAPITreeOf(t, version)
		paths, _ := tree.(map[string]any)["paths"].(map[string]any)
		checked := 0
		for _, pattern := range slices.Sorted(maps.Keys(paths)) {
			item, _ := paths[pattern].(map[string]any)
			for _, method := range slices.Sorted(maps.Keys(item)) {
				operation, _ := item[method].(map[string]any)
				for _, form := range forms {
					schema := apitest.OpenAPIAt(operation, "responses", "400", "content", form.mediaType, "schema")
					encoded, err := json.Marshal(schema)
					if err != nil {
						t.Fatal(err)
					}
					if !strings.Contains(string(encoded), `"`+api.SchemaPrefix+form.unknown+`"`) {
						continue
					}
					checked++
					refs := openAPIAnyOfRefs(schema)
					if !slices.Contains(refs, api.SchemaPrefix+form.unknown) || !slices.Contains(refs, api.SchemaPrefix+form.plain) {
						t.Errorf("%s %s answers 400 with %s, want an anyOf that holds %s beside %s",
							strings.ToUpper(method), pattern, encoded, form.plain, form.unknown)
					}
				}
			}
		}
		if checked == 0 {
			t.Fatalf("no operation of the /api/v%d document answers 400 with the refusal of an undeclared query key, so this test read nothing", version)
		}
	})
}

// An `enum` tag states the values a field takes, and for a slice field those are the values of
// its elements. jsonschema-go puts the tag's enum on the schema of the field it is written on,
// which for a []string is the array, and a document that said so would promise a client one of
// those strings where the route takes a list of them: ProjectGatedStepsInput.steps was generated
// as `"decisions" | "criteria" | "spec" | null` until openAPIEnumOntoItems moved it. So every
// enum of the document sits where its Go field says, and a reader of the schema can tell which.
// The whole document is walked rather than the top-level properties of its component schemas,
// since the emitter moves a query parameter's enum (queryParameters) and a nested object's by
// the same call, and an enum left on an array there reads the same way to a client.
// If this test fails because it is brittle, delete it.
func TestEveryEnumSitsWhereItsGoFieldPutsIt(t *testing.T) {
	t.Parallel()
	const workspacePath = "/components/schemas/AttemptPlanTask/properties/workspace"
	workspaceSeen := false
	testserver.EachOpenAPIDocument(t, func(t *testing.T, tree any, _ apitest.OpenAPIDocumentForTest) {
		read := 0
		var misplaced []string
		apitest.WalkOpenAPI(tree, "", func(path string, node map[string]any) {
			if path == workspacePath {
				workspaceSeen = true
				want := []any{"issue", "worktree", "pod"}
				if got, _ := node["enum"].([]any); !slices.Equal(got, want) {
					t.Errorf("%s enum = %v, want %v", path, got, want)
				}
			}
			if enum, carried := node["enum"].([]any); carried {
				read++
				if openAPITypeHolds(node["type"], "array") {
					misplaced = append(misplaced, fmt.Sprintf("%s is an array and carries the enum "+
						"%v on the array itself: a list's values are its items', so the document says "+
						"the field is one of them rather than a list of them", path, enum))
				}
			}
			if items, nested := node["items"].(map[string]any); nested {
				if _, carried := items["enum"]; carried && !openAPITypeHolds(node["type"], "array") {
					misplaced = append(misplaced, fmt.Sprintf("%s carries an enum on its items and is no array", path))
				}
			}
		})
		sort.Strings(misplaced)
		for _, found := range misplaced {
			t.Error(found)
		}
		if read == 0 {
			t.Fatal("the document declares no enum at all, so this test proves nothing")
		}
	})
	if !workspaceSeen {
		t.Errorf("no document has the workflow attempt's workspace at %s", workspacePath)
	}
}

// JSON Schema 2020-12 §6.5.3 says the entries of an object's `required` are unique, so a
// document that lists one twice is invalid however kindly a generator reads it: the one in hand
// (openapi-typescript 7.13.0) accepts it, and a stricter consumer need not. The emitter would
// repeat a name wherever a shaped read shadows a field of the row it embeds, since the
// reflector walks the embedded struct's fields into the object beside the shadowing one and
// both reach interceptProp under the same json name. The emitted tree is walked whole rather
// than its component schemas alone: a request body's nested objects are written where they
// stand and carry a required of their own.
// If this test fails because it is brittle, delete it.
func TestNoSchemaRequiresOneNameTwice(t *testing.T) {
	t.Parallel()
	testserver.EachOpenAPIDocument(t, func(t *testing.T, tree any, _ apitest.OpenAPIDocumentForTest) {
		read := 0
		var repeated []string
		apitest.WalkOpenAPI(tree, "", func(path string, node map[string]any) {
			required, isList := node["required"].([]any)
			if !isList {
				return
			}
			read++
			seen := map[string]bool{}
			for _, entry := range required {
				name, isString := entry.(string)
				if !isString {
					continue
				}
				if seen[name] {
					repeated = append(repeated, fmt.Sprintf("%s requires %s twice", path, name))
				}
				seen[name] = true
			}
		})
		sort.Strings(repeated)
		for _, found := range repeated {
			t.Error(found)
		}
		if read == 0 {
			t.Fatal("the document declares no required at all, so this test proves nothing")
		}
	})
}

func openAPITypeHolds(declared any, want string) bool {
	switch value := declared.(type) {
	case string:
		return value == want
	case []any:
		return slices.Contains(value, any(want))
	}
	return false
}

func openAPIAnyOfRefs(schema map[string]any) []string {
	alternatives, _ := schema["anyOf"].([]any)
	refs := make([]string, 0, len(alternatives))
	for _, alternative := range alternatives {
		if ref, isRef := alternative.(map[string]any)["$ref"].(string); isRef {
			refs = append(refs, ref)
		}
	}
	return refs
}

// R1 of dispatch://INFRA-4071/spec: one item has one shape. The 201 answer the /api/v2 document
// gives POST /api/v2/projects holds exactly the members of an item of GET /api/v2/projects's page,
// each $ref followed to the schema it names, default_assignee among them, the default the create
// stored. A create that answers a project under another name of a member (default_repo),
// or with a member the list's item
// does not hold, fails here.
// If this test fails because it is brittle, delete it.
func TestTheV2CreateOfAProjectAnswersTheItemItsListPages(t *testing.T) {
	t.Parallel()
	var document map[string]any
	if err := json.Unmarshal(testserver.RenderOpenAPI(t, core.ApiV2ForTest), &document); err != nil {
		t.Fatalf("decode the /api/v2 document: %v", err)
	}
	resolve := func(schema map[string]any) map[string]any {
		for {
			reference, names := schema["$ref"].(string)
			if !names {
				return schema
			}
			schema = apitest.OpenAPIAt(document, "components", "schemas", strings.TrimPrefix(reference, api.SchemaPrefix))
		}
	}
	answer := func(method, status string) map[string]any {
		return resolve(apitest.OpenAPIAt(document, "paths", "/api/v2/projects", method, "responses", status, "content", "application/json", "schema"))
	}
	membersOf := func(schema map[string]any) []string {
		properties, _ := schema["properties"].(map[string]any)
		return slices.Sorted(maps.Keys(properties))
	}
	created := membersOf(answer("post", "201"))
	listed := membersOf(resolve(apitest.OpenAPIAt(answer("get", "200"), "properties", "items", "items")))
	if len(listed) == 0 {
		t.Fatalf("the /api/v2 document declares no members of an item of GET /api/v2/projects's page")
	}
	if !slices.Equal(created, listed) {
		t.Errorf("POST /api/v2/projects answers 201 the members %v, and an item of GET /api/v2/projects's page "+
			"holds %v: one project has one shape at /api/v2", created, listed)
	}
	if !slices.Contains(created, "default_assignee") {
		t.Errorf("POST /api/v2/projects answers 201 the members %v, without default_assignee, the default the create stored", created)
	}
}

type (
	rawFieldTwiceE struct {
		X json.RawMessage `json:"x"`
	}
	rawFieldTwiceD struct{ rawFieldTwiceE }
	rawFieldTwiceC struct {
		rawFieldTwiceE
		rawFieldTwiceD
	}
	rawFieldShadowF struct {
		Z string          `json:"z"`
		N json.RawMessage `json:"n"`
	}
	rawFieldShadowG struct {
		rawFieldShadowF
		N json.RawMessage `json:"n"`
	}
)

// TestARawFieldRowIsToldToTheStructThatDeclaresItsField holds rawFieldMatch to its three answers
// for a property its carrier reaches more than once: one struct reached twice takes its row once;
// a shadow alike its embedded field is refused, naming both structs, where a row names either; and
// the same shadow takes no row, and is no refusal, where no row names either.
// If this test fails because it is brittle, delete it.
func TestARawFieldRowIsToldToTheStructThatDeclaresItsField(t *testing.T) {
	t.Parallel()
	row := api.RawFieldForTest{Fragment: api.OpenAPITimestampForTest, Nullable: true}
	twiceE, twiceC := reflect.TypeOf(rawFieldTwiceE{}), reflect.TypeOf(rawFieldTwiceC{})
	shadowF, shadowG := reflect.TypeOf(rawFieldShadowF{}), reflect.TypeOf(rawFieldShadowG{})

	key, named, err := api.RawFieldMatchForTest(twiceC, "x", twiceE.Field(0), map[api.RawFieldKeyOfForTest]api.RawFieldForTest{{Owner: twiceE, Field: "x"}: row})
	if err != nil || !named || key != (api.RawFieldKeyOfForTest{Owner: twiceE, Field: "x"}) {
		t.Errorf("rawFieldTwiceC's x answered (%v, %v, %v), want the row of rawFieldTwiceE's x and no error", key, named, err)
	}

	_, named, err = api.RawFieldMatchForTest(shadowG, "n", shadowG.Field(1), map[api.RawFieldKeyOfForTest]api.RawFieldForTest{{Owner: shadowF, Field: "n"}: row})
	if err == nil || named {
		t.Errorf("rawFieldShadowG's n with a row of rawFieldShadowF's answered (named %v, error %v), want a refusal", named, err)
	} else {
		for _, declarer := range []reflect.Type{shadowF, shadowG} {
			if !strings.Contains(err.Error(), declarer.String()) {
				t.Errorf("the refusal %q does not name %s", err, declarer)
			}
		}
	}

	key, named, err = api.RawFieldMatchForTest(shadowG, "n", shadowG.Field(1), map[api.RawFieldKeyOfForTest]api.RawFieldForTest{})
	if err != nil || named || key != (api.RawFieldKeyOfForTest{}) {
		t.Errorf("rawFieldShadowG's n with no row answered (%v, %v, %v), want no row and no error", key, named, err)
	}
}

// If this test fails because it is brittle, delete it.
func TestWriteRecipientObjectSchemasKeepTheirNames(t *testing.T) {
	t.Parallel()
	testserver.EachOpenAPIVersion(t, func(t *testing.T, version core.ApiVersionForTest) {
		emitter, _ := api.NewOpenAPIEmitterForTest(version, nil)
		original, err := api.OpenAPIEmitterSchemaForTest(emitter, model.Project{})
		if err != nil {
			t.Fatal(err)
		}
		name := strings.TrimPrefix(original["$ref"].(string), api.SchemaPrefix)
		components := api.OpenAPIEmitterReflectorForTest(emitter).SpecEns().ComponentsEns()
		want := maps.Clone(components.Schemas[name])
		properties := maps.Clone(want["properties"].(map[string]any))
		properties["write_recipients"] = map[string]any{"$ref": api.SchemaPrefix + "WriteRecipients"}
		want["properties"] = properties
		for attempt := range 3 {
			answer, err := api.OpenAPIEmitterRecipientAnswerForTest(emitter, original)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(answer, original) {
				t.Fatalf("attempt %d renamed the answer %v to %v", attempt, original, answer)
			}
			if !reflect.DeepEqual(components.Schemas[name], want) {
				t.Fatalf("attempt %d changed %s beyond its optional write_recipients member: got %v, want %v",
					attempt, name, components.Schemas[name], want)
			}
			if _, err := api.OpenAPIEmitterSchemaForTest(emitter, []model.Project{}); err != nil {
				t.Fatal(err)
			}
		}
		if !reflect.DeepEqual(components.Schemas[name], want) {
			t.Fatalf("reflecting another root lost %s's optional write_recipients member", name)
		}
	})
}

type (
	openAPISharedLeaf struct {
		Name string `json:"name"`
	}
	openAPIFirstRoot struct {
		Leaf openAPISharedLeaf `json:"leaf"`
	}
	openAPISecondRoot struct {
		Leaves []openAPISharedLeaf `json:"leaves"`
		Spare  *openAPISharedLeaf  `json:"spare,omitempty"`
	}
)

// TestALaterRootRefersToWhatAnEarlierRootDeclared: a root the emitter reflects after another
// that declared a type it reaches refers to that declaration rather than walking the type again
// (referDeclared), and the emitter then declares what the two roots declare each alone.
func TestALaterRootRefersToWhatAnEarlierRootDeclared(t *testing.T) {
	t.Parallel()
	testserver.EachOpenAPIVersion(t, func(t *testing.T, version core.ApiVersionForTest) {
		fresh := func() *api.OpenAPIEmitterForTest {
			emitter, _ := api.NewOpenAPIEmitterForTest(version, nil)
			return emitter
		}
		declares := func(emitter *api.OpenAPIEmitterForTest, roots ...any) map[string]map[string]any {
			t.Helper()
			for _, root := range roots {
				if _, err := api.OpenAPIEmitterSchemaForTest(emitter, root); err != nil {
					t.Fatal(err)
				}
			}
			if len(api.OpenAPIEmitterFailuresForTest(emitter)) > 0 {
				t.Fatalf("the emit failed: %v", api.OpenAPIEmitterFailuresForTest(emitter))
			}
			return api.OpenAPIEmitterReflectorForTest(emitter).SpecEns().ComponentsEns().Schemas
		}
		both := declares(fresh(), openAPIFirstRoot{}, openAPISecondRoot{})
		apart := declares(fresh(), openAPIFirstRoot{})
		maps.Copy(apart, declares(fresh(), openAPISecondRoot{}))
		if !reflect.DeepEqual(both, apart) {
			t.Errorf("the two roots reflected by one emitter declare %v, want what each declares alone: %v", both, apart)
		}
	})
}

// A push's base_runs names a GitHub run and attempt, both required since the cause reader shipped.
// A client built against that schema refuses an item without the two numbers, so the build
// tester's staging and push pair, which is another fact, rides in build.result.base_runs instead.
func TestTheV2PushBaseRunsStayRunAndAttemptAndBuildBasesRideInTheBuildResult(t *testing.T) {
	t.Parallel()
	tree, _ := testserver.ReadOpenAPITreeOf(t, core.ApiV2ForTest)
	root, _ := tree.(map[string]any)
	resolve := func(schema map[string]any) map[string]any {
		for {
			reference, names := schema["$ref"].(string)
			if !names {
				return schema
			}
			schema = apitest.OpenAPIAt(root, "components", "schemas", strings.TrimPrefix(reference, "#/components/schemas/"))
		}
	}
	members := func(schema map[string]any) []string {
		properties, _ := schema["properties"].(map[string]any)
		return slices.Sorted(maps.Keys(properties))
	}
	push := apitest.OpenAPIAt(root, "components", "schemas", "MergeBotStagingPushV2")
	if len(members(push)) == 0 {
		t.Fatal("the /api/v2 document declares no members of MergeBotStagingPushV2, so this test reads nothing")
	}
	base := resolve(apitest.OpenAPIAt(push, "properties", "base_runs", "items"))
	if got := members(base); !slices.Equal(got, []string{"attempt", "run"}) {
		t.Errorf("an item of a push's base_runs holds %v, want run and attempt alone", got)
	}
	if got := openAPIRequiredOf(t, "an item of a push's base_runs", base); !slices.Equal(got, []string{"attempt", "run"}) {
		t.Errorf("an item of a push's base_runs requires %v, want run and attempt", got)
	}
	result := apitest.OpenAPIAt(resolve(apitest.OpenAPIAt(push, "properties", "build")), "properties", "result")
	if refs := openAPIAnyOfRefs(result); len(refs) > 0 {
		result = map[string]any{"$ref": refs[0]}
	}
	result = resolve(result)
	if len(members(result)) == 0 {
		t.Fatal("the /api/v2 document declares no members of a push's build.result, so this test reads nothing")
	}
	if got := members(resolve(apitest.OpenAPIAt(result, "properties", "base_runs", "items"))); !slices.Equal(got, []string{"push", "staging"}) {
		t.Errorf("an item of build.result.base_runs holds %v, want the staging and push pair of the build tester's journal", got)
	}
	if required := openAPIRequiredOf(t, "build.result", result); slices.Contains(required, "base_runs") {
		t.Errorf("build.result requires base_runs (%v), want a member an older client need not get", required)
	}
}

// A push gives how it ended: completed_at, the time the bot first saw its run end, or null;
// timed_out, the jobs of a stored timeout; and cancel, its stored lost work or null. Each is
// always present, so a client tells "none" from a server that does not give it. A cancel's reason
// and named are as stored, so each takes null where Dispatch stored none: null named is "not
// known", an empty list "names none".
func TestTheV2PushGivesItsEndItsTimeoutAndItsLostWork(t *testing.T) {
	t.Parallel()
	tree, _ := testserver.ReadOpenAPITreeOf(t, core.ApiV2ForTest)
	schemas := apitest.OpenAPIAt(tree.(map[string]any), "components", "schemas")
	members := func(schema map[string]any) []string {
		properties, _ := schema["properties"].(map[string]any)
		return slices.Sorted(maps.Keys(properties))
	}
	closed := func(name string, schema map[string]any, want []string) {
		t.Helper()
		if got := members(schema); !slices.Equal(got, want) {
			t.Errorf("%s holds %v, want %v", name, got, want)
		}
		if got := openAPIRequiredOf(t, name, schema); !slices.Equal(got, want) {
			t.Errorf("%s requires %v, want %v", name, got, want)
		}
		if schema["additionalProperties"] != false {
			t.Errorf("%s is not a closed object: additionalProperties %v", name, schema["additionalProperties"])
		}
	}
	push := apitest.OpenAPIAt(schemas, "MergeBotStagingPushV2")
	if len(members(push)) == 0 {
		t.Fatal("the /api/v2 document declares no members of MergeBotStagingPushV2, so this test reads nothing")
	}
	required := openAPIRequiredOf(t, "MergeBotStagingPushV2", push)
	for _, member := range []string{"cancel", "completed_at", "timed_out"} {
		if !slices.Contains(members(push), member) || !slices.Contains(required, member) {
			t.Errorf("MergeBotStagingPushV2 holds %v and requires %v, want %s held and required", members(push), required, member)
		}
	}
	completed := apitest.OpenAPIAt(push, "properties", "completed_at")
	if !openAPITypeHolds(completed["type"], "null") || !openAPITypeHolds(completed["type"], "string") || completed["format"] != "date-time" {
		t.Errorf("a push's completed_at = %v, want a date-time or null", completed)
	}
	timedOut := apitest.OpenAPIAt(push, "properties", "timed_out")
	if timedOut["type"] != "array" || openAPITypeHolds(timedOut["type"], "null") || apitest.OpenAPIAt(timedOut, "items")["type"] != "string" {
		t.Errorf("a push's timed_out = %v, want a list of job names that is never null", timedOut)
	}
	cancel := apitest.OpenAPIAt(push, "properties", "cancel")
	alternatives, _ := cancel["anyOf"].([]any)
	nullable := slices.ContainsFunc(alternatives, func(alternative any) bool {
		kind, _ := alternative.(map[string]any)
		return kind["type"] == "null"
	})
	if refs := openAPIAnyOfRefs(cancel); !slices.Equal(refs, []string{"#/components/schemas/MergeBotStagingPushCancelV2"}) || !nullable {
		t.Errorf("a push's cancel = %v, want MergeBotStagingPushCancelV2 or null", cancel)
	}
	lost := apitest.OpenAPIAt(schemas, "MergeBotStagingPushCancelV2")
	closed("MergeBotStagingPushCancelV2", lost, []string{"named", "reason", "works"})
	if named := apitest.OpenAPIAt(lost, "properties", "named"); !openAPITypeHolds(named["type"], "array") || !openAPITypeHolds(named["type"], "null") || apitest.OpenAPIAt(named, "items")["type"] != "integer" {
		t.Errorf("a cancel's named = %v, want a list of pull request numbers or null", named)
	}
	if reason := apitest.OpenAPIAt(lost, "properties", "reason"); !openAPITypeHolds(reason["type"], "string") || !openAPITypeHolds(reason["type"], "null") {
		t.Errorf("a cancel's reason = %v, want a string or null", reason)
	}
	works := apitest.OpenAPIAt(lost, "properties", "works")
	if works["type"] != "array" || apitest.OpenAPIAt(works, "items")["$ref"] != "#/components/schemas/MergeBotStagingPushCancelWorkV2" {
		t.Errorf("a cancel's works = %v, want a list of MergeBotStagingPushCancelWorkV2 that is never null", works)
	}
	work := apitest.OpenAPIAt(schemas, "MergeBotStagingPushCancelWorkV2")
	closed("MergeBotStagingPushCancelWorkV2", work, []string{"observed_at", "run", "work"})
	if observed := apitest.OpenAPIAt(work, "properties", "observed_at"); observed["type"] != "string" || observed["format"] != "date-time" {
		t.Errorf("a lost work's observed_at = %v, want a date-time that is never null", observed)
	}
	if run := apitest.OpenAPIAt(work, "properties", "run"); run["type"] != "integer" || run["format"] != "int64" {
		t.Errorf("a lost work's run = %v, want an int64", run)
	}
	if name := apitest.OpenAPIAt(work, "properties", "work"); name["type"] != "string" {
		t.Errorf("a lost work's work = %v, want a string", name)
	}
}

// A staging gives tested_at, the time the bot stored its passed verdict, or null. It is always
// present, so a client tells "never passed" from a server that does not give it.
func TestTheV2StagingGivesWhenItsTestPassed(t *testing.T) {
	t.Parallel()
	tree, _ := testserver.ReadOpenAPITreeOf(t, core.ApiV2ForTest)
	staging := apitest.OpenAPIAt(tree.(map[string]any), "components", "schemas", "MergeBotStagingV2")
	properties, _ := staging["properties"].(map[string]any)
	if len(properties) == 0 {
		t.Fatal("the /api/v2 document declares no members of MergeBotStagingV2, so this test reads nothing")
	}
	if required := openAPIRequiredOf(t, "MergeBotStagingV2", staging); properties["tested_at"] == nil || !slices.Contains(required, "tested_at") {
		t.Errorf("MergeBotStagingV2 holds %v and requires %v, want tested_at held and required", slices.Sorted(maps.Keys(properties)), required)
	}
	tested, _ := properties["tested_at"].(map[string]any)
	if !openAPITypeHolds(tested["type"], "null") || !openAPITypeHolds(tested["type"], "string") || tested["format"] != "date-time" {
		t.Errorf("a staging's tested_at = %v, want a date-time or null", tested)
	}
}

func TestTheV2StagingSchemaAllowsAnAbsentOrEmptyMainRunsList(t *testing.T) {
	t.Parallel()
	tree, _ := testserver.ReadOpenAPITreeOf(t, core.ApiV2ForTest)
	schemas := apitest.OpenAPIAt(tree.(map[string]any), "components", "schemas")
	staging := apitest.OpenAPIAt(schemas, "MergeBotStagingV2")
	runs := apitest.OpenAPIAt(staging, "properties", "main_runs")
	minItems, _ := runs["minItems"].(float64)
	if runs["type"] != "array" || minItems > 0 ||
		apitest.OpenAPIAt(runs, "items")["$ref"] != "#/components/schemas/MergeBotMainRunV2" ||
		slices.Contains(openAPIRequiredOf(t, "staging", staging), "main_runs") {
		t.Fatalf("main_runs schema = %v, want an optional array that can be empty", runs)
	}
	run := apitest.OpenAPIAt(schemas, "MergeBotMainRunV2")
	if got := apitest.OpenAPIAt(run, "properties", "build")["$ref"]; got != "#/components/schemas/MergeBotBuildRunV2" {
		t.Errorf("main run build schema = %v, want the staged batch's build run schema", got)
	}
}

func TestInvocationRefusalSchemasAcceptStepsOnlyOnV2KeyedWrites(t *testing.T) {
	t.Parallel()
	for _, version := range testserver.OpenAPIVersions {
		t.Run(fmt.Sprintf("v%d", version), func(t *testing.T) {
			raw := testserver.RenderOpenAPI(t, version)
			read, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
			if err != nil {
				t.Fatal(err)
			}
			document := read.(map[string]any)
			t.Run("request_headers", func(t *testing.T) {
				testInvocationRequestHeaders(t, version, document)
			})
			if version == core.ApiV1ForTest {
				read, err := jsonschema.UnmarshalJSON(bytes.NewReader(testserver.BuiltOpenAPIOf(t, core.ApiV1ForTest)))
				if err != nil {
					t.Fatal(err)
				}
				committed := read.(map[string]any)
				if !reflect.DeepEqual(document["paths"], committed["paths"]) ||
					!reflect.DeepEqual(document["components"], committed["components"]) {
					t.Error("invocation refusal schemas changed the v1 contract")
				}
				return
			}
			compiler := jsonschema.NewCompiler()
			compiler.DefaultDraft(jsonschema.Draft2020)
			location := fmt.Sprintf("https://example.com/dispatch-v%d.json", version)
			if err := compiler.AddResource(location, document); err != nil {
				t.Fatal(err)
			}
			contract := &testserver.TourContract{Location: location, Document: document, Compiler: compiler, Compiled: map[string]*jsonschema.Schema{}}
			prefix := core.VersionPrefixForTest(version)
			for _, row := range []struct {
				path, method, status, body string
				keyed                      bool
			}{
				{prefix + "/issues/{key}/comments", "post", "default", `{"code":"NOT_AUTHOR","error":"refused"}`, true},
				{prefix + "/issues/{key}/comments", "post", "400", `{"code":"QUERY_KEY_UNKNOWN","error":"refused","key":"unknown","declared":[]}`, true},
				{prefix + "/issues/{key}", "patch", "409", `{"code":"PARENT_STATUS_CONFLICT","error":"refused","issues":[],"changed":[]}`, true},
				{prefix + "/issues/{key}", "get", "default", `{"code":"ISSUE_NOT_FOUND","error":"refused"}`, false},
			} {
				schema, err := contract.CompileAt("paths", row.path, row.method, "responses", row.status, "content", apirefusal.ProblemContentType, "schema")
				if err != nil {
					t.Fatal(err)
				}
				var body map[string]any
				if err := json.Unmarshal([]byte(row.body), &body); err != nil {
					t.Fatal(err)
				}
				body["type"], body["title"], body["status"], body["detail"] = "about:blank", "Refused", float64(http.StatusConflict), body["error"]
				if err := schema.Validate(body); err != nil {
					t.Fatalf("%s %s %s without steps: %v", row.method, row.path, row.status, err)
				}
				body["invocation_steps"] = []any{map[string]any{"key": "note", "state": "answered", "status": float64(201)}}
				err = schema.Validate(body)
				if row.keyed {
					if err != nil {
						t.Errorf("%s %s %s rejects durable steps: %v", row.method, row.path, row.status, err)
					}
					body["invocation_steps"] = []any{map[string]any{"key": "note", "state": "recovered", "status": nil}}
					if err := schema.Validate(body); err != nil {
						t.Errorf("%s %s rejects a nullable stored status: %v", row.method, row.path, err)
					}
					body["invocation_steps"] = []any{map[string]any{"key": "note", "state": "answered", "status": float64(201), "response": "private"}}
					if err := schema.Validate(body); err == nil {
						t.Errorf("%s %s accepts private step members", row.method, row.path)
					}
					body["invocation_steps"] = nil
					if err := schema.Validate(body); err == nil {
						t.Errorf("%s %s accepts null steps rather than an array", row.method, row.path)
					}
					delete(body, "invocation_steps")
					body["unexpected"] = true
					if err := schema.Validate(body); err == nil {
						t.Errorf("%s %s no longer closes its refusal object", row.method, row.path)
					}
				} else if err == nil {
					t.Errorf("%s %s gained invocation steps on a read", row.method, row.path)
				}
			}
		})
	}
}

// The hooks' own document describes the test hooks at both of their paths, and only the keyed writes
// at /api/v2 declare the headers.
func TestTheHooksDocumentDeclaresInvocationHeadersOnV2KeyedWritesAlone(t *testing.T) {
	t.Parallel()
	files, err := testserver.RenderedOpenAPI()
	if err != nil {
		t.Fatalf("RenderOpenAPI: %v", err)
	}
	at := slices.IndexFunc(files, func(file api.OpenAPIFile) bool { return file.Name == api.OpenAPITestHooksDocument })
	if at < 0 {
		t.Fatalf("RenderOpenAPI rendered no %s", api.OpenAPITestHooksDocument)
	}
	var document map[string]any
	if err := json.Unmarshal(files[at].Bytes, &document); err != nil {
		t.Fatal(err)
	}
	routes := api.ServerRoutesForTest(api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{TestHooks: core.TestHooks{Enabled: true}}}))
	hooks := slices.DeleteFunc(slices.Clone(routes), func(route core.ApiRouteForTest) bool {
		return testserver.OpenAPIDocumentOf(route) != api.OpenAPITestHooksDocument
	})
	if keyed := requireInvocationHeaders(t, document, hooks); keyed == 0 {
		t.Fatal("no test hook is a keyed write, so this test read no header")
	}
}

func requireInvocationHeaders(t *testing.T, document map[string]any, routes []core.ApiRouteForTest) int {
	t.Helper()
	keyed := 0
	names := []string{
		contracts.IdempotencyKeyHeader,
		contracts.DispatchInvocationIDHeader,
		contracts.DispatchInvocationDigestHeader,
	}
	for _, route := range routes {
		want := route.Version == core.ApiV2ForTest && usecases.KeyedMethodForTest(route)
		if want {
			keyed++
		}
		operation := apitest.OpenAPIAt(document, "paths", route.Pattern, strings.ToLower(route.Method))
		parameters, _ := operation["parameters"].([]any)
		headers := map[string]map[string]any{}
		for _, raw := range parameters {
			parameter := raw.(map[string]any)
			name, _ := parameter["name"].(string)
			if !slices.Contains(names, name) {
				continue
			}
			if parameter["in"] != "header" {
				t.Errorf("%s %s declares %s outside the headers", route.Method, route.Pattern, name)
			}
			if headers[name] != nil {
				t.Errorf("%s %s declares %s twice", route.Method, route.Pattern, name)
			}
			headers[name] = parameter
		}
		for _, name := range names {
			parameter, present := headers[name]
			if present != want {
				t.Errorf("%s %s declares %s: %t, want %t", route.Method, route.Pattern, name, present, want)
			}
			required := parameter["required"] == true
			if want := route.RequiresRequestKey && name == contracts.IdempotencyKeyHeader; required != want {
				t.Errorf("%s %s requires the %s header: %t, want %t", route.Method, route.Pattern, name, required, want)
			}
		}
	}
	return keyed
}

func testInvocationRequestHeaders(t *testing.T, version core.ApiVersionForTest, document map[string]any) {
	t.Helper()
	requireInvocationHeaders(t, document, api.OpenAPIRoutesForTest(version))
	if version != core.ApiV2ForTest {
		return
	}
	operation := apitest.OpenAPIAt(document, "paths", "/api/v2/issues/{key}/comments", "post")
	parameters, _ := operation["parameters"].([]any)
	for _, row := range []struct {
		name    string
		valid   []string
		invalid []string
	}{
		{
			name:  contracts.IdempotencyKeyHeader,
			valid: []string{"a", "Step-1:._9", `"Step-1:._9"`, strings.Repeat("k", 128), `"` + strings.Repeat("k", 128) + `"`, " \t\"step\"\t "},
			invalid: []string{
				"", `""`, `"step`, `step"`, `"step\"key"`, `"step\\key"`, "step/key", "step key",
				"step,other", `"step";p=1`, "étape", strings.Repeat("k", 129), `"` + strings.Repeat("k", 129) + `"`, "step\n",
			},
		},
		{
			name:  contracts.DispatchInvocationIDHeader,
			valid: []string{"a", "Invocation-1:._9", strings.Repeat("i", 128)},
			invalid: []string{
				"", `"invocation"`, " invocation", "invocation ", "invocation/step", "invocation,other",
				"invocation;v=1", "invocation\t", "invocation\n", "invocación", strings.Repeat("i", 129),
			},
		},
		{
			name:  contracts.DispatchInvocationDigestHeader,
			valid: []string{strings.Repeat("0", 64), strings.Repeat("abcdef", 10) + "abcd", strings.Repeat("ABCDEF", 10) + "ABCD", strings.Repeat("aB09", 16)},
			invalid: []string{
				"", strings.Repeat("a", 63), strings.Repeat("a", 65), strings.Repeat("g", 64),
				" " + strings.Repeat("a", 64), `"` + strings.Repeat("a", 64) + `"`, strings.Repeat("é", 64), strings.Repeat("a", 64) + "\n",
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			var schema map[string]any
			for _, raw := range parameters {
				parameter := raw.(map[string]any)
				if parameter["name"] == row.name && parameter["in"] == "header" {
					schema, _ = parameter["schema"].(map[string]any)
				}
			}
			if schema == nil {
				t.Fatalf("POST /api/v2/issues/{key}/comments declares no %s header schema", row.name)
			}
			compiler := jsonschema.NewCompiler()
			compiler.DefaultDraft(jsonschema.Draft2020)
			const location = "https://example.com/header.json"
			if err := compiler.AddResource(location, schema); err != nil {
				t.Fatal(err)
			}
			compiled, err := compiler.Compile(location)
			if err != nil {
				t.Fatal(err)
			}
			for _, value := range row.valid {
				if err := compiled.Validate(value); err != nil {
					t.Errorf("%s rejects valid value %q: %v", row.name, value, err)
				}
			}
			for _, value := range row.invalid {
				if err := compiled.Validate(value); err == nil {
					t.Errorf("%s accepts malformed value %q", row.name, value)
				}
			}
			if err := compiled.Validate(float64(1)); err == nil {
				t.Errorf("%s accepts a number instead of header text", row.name)
			}
		})
	}
}

// A member that a row's answer can leave out at a cut is one a client cannot count on, so the
// /api/v2 document requires only those whose field names the client that needs it (StillRequired).
func TestTheV2DocumentRequiresNoMemberARowLeavesOutAtACut(t *testing.T) {
	t.Parallel()
	tree, _ := testserver.ReadOpenAPITreeOf(t, core.ApiV2ForTest)
	document := tree.(map[string]any)
	resolve := func(schema map[string]any) []map[string]any {
		found := []map[string]any{}
		pending := []map[string]any{schema}
		for len(pending) > 0 {
			next := pending[0]
			pending = pending[1:]
			if reference, named := next["$ref"].(string); named {
				pending = append(pending, apitest.OpenAPIAt(document, "components", "schemas", strings.TrimPrefix(reference, api.SchemaPrefix)))
				continue
			}
			found = append(found, next)
			for _, keyword := range []string{"anyOf", "oneOf", "allOf"} {
				arms, _ := next[keyword].([]any)
				for _, arm := range arms {
					pending = append(pending, arm.(map[string]any))
				}
			}
		}
		return found
	}
	rows, members := 0, 0
	for served, route := range testserver.ServedWithRows(apptest.Table(false)) {
		name := route.Method + " " + route.Pattern
		if !core.ApiRouteDecodedForTest(route) || !testserver.RowAnswersAsOf(route) {
			continue
		}
		rows++
		answer := apitest.OpenAPIAt(document, "paths", served.Pattern, "get", "responses", "200", "content", "application/json", "schema")
		for _, field := range route.AbsentFields {
			holders := resolve(answer)
			segments := strings.Split(strings.TrimPrefix(field.Pointer, "/"), "/")
			for _, segment := range segments[:len(segments)-1] {
				var below []map[string]any
				for _, holder := range holders {
					next, held := holder["items"].(map[string]any)
					if segment != "*" {
						properties, _ := holder["properties"].(map[string]any)
						next, held = properties[segment].(map[string]any)
					}
					if held {
						below = append(below, resolve(next)...)
					}
				}
				holders = below
			}
			member, declared := segments[len(segments)-1], false
			for _, holder := range holders {
				if properties, _ := holder["properties"].(map[string]any); properties[member] == nil {
					continue
				}
				declared = true
				if required := slices.Contains(openAPIRequiredOf(t, name, holder), member); required != (field.StillRequired != "") {
					t.Errorf("%s can leave %s out at a cut and says that it is still required because %q; the /api/v2 document requires %s: %t",
						name, field.Pointer, field.StillRequired, member, required)
				}
			}
			if !declared {
				t.Errorf("%s leaves %s out at a cut, and the /api/v2 document declares no such member of its answer", name, field.Pointer)
			}
			members++
		}
	}
	if rows == 0 || members == 0 {
		t.Fatalf("read %d members of %d /api/v2 rows that answer a past time, so this test proves nothing", members, rows)
	}
}

func openAPIRequiredOf(t *testing.T, name string, schema map[string]any) []string {
	t.Helper()
	held, carried := schema["required"].([]any)
	if !carried {
		return nil
	}
	required := make([]string, 0, len(held))
	for _, property := range held {
		text, isText := property.(string)
		if !isText {
			t.Errorf("%s requires %v, which is no property name", name, property)
			continue
		}
		required = append(required, text)
	}
	sort.Strings(required)
	return required
}

type openAPIPointerMembers struct {
	Carried int `json:"carried"`
}

type openAPIPointerHolder struct {
	Own int `json:"own"`
	*openAPIPointerMembers
}

func TestNoDocumentRequiresAMemberThatAnEmbeddedPointerCarries(t *testing.T) {
	t.Parallel()
	written, err := json.Marshal(openAPIPointerHolder{})
	if err != nil {
		t.Fatal(err)
	}
	if string(written) != `{"own":0}` {
		t.Fatalf("a holder whose embedded pointer is nil marshals to %s, want its own member alone", written)
	}
	testserver.EachOpenAPIVersion(t, func(t *testing.T, version core.ApiVersionForTest) {
		emitter, _ := api.NewOpenAPIEmitterForTest(version, nil)
		root, err := api.OpenAPIEmitterSchemaForTest(emitter, openAPIPointerHolder{})
		if err != nil {
			t.Fatal(err)
		}
		name := strings.TrimPrefix(fmt.Sprint(root["$ref"]), api.SchemaPrefix)
		holder := api.OpenAPIEmitterReflectorForTest(emitter).SpecEns().ComponentsEns().Schemas[name]
		properties, _ := holder["properties"].(map[string]any)
		if properties["own"] == nil || properties["carried"] == nil {
			t.Fatalf("the schema %q of the holder is %v, want the members own and carried", name, holder)
		}
		if required := openAPIRequiredOf(t, name, holder); !slices.Equal(required, []string{"own"}) {
			t.Errorf("%s requires %v, want own alone", name, required)
		}
	})
}
