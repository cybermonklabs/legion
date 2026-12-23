package api

// routes_v2_tour_test.go is the route tour of dispatch://INFRA-4071: one step per /api/v2 route
// the rules of /api/v2 bind - every route but the rows of the INFRA-979 tree and the test hooks -
// each a request the route answers with a status the step names, on a server of its own
// (newRouteTour), and subtests that send every step again in the ways R1, R4, R6, R7 and R8 say
// every route answers alike.
//
// Each group of routes registers its steps in a file of its own, routes_v2_tour_<group>_test.go,
// with an init function:
//
//	func init() { addTourSteps("asks", asksTourSteps) }
//
//	func asksTourSteps() []tourStep {
//		return []tourStep{{
//			Method: http.MethodGet, Pattern: "/asks/{id}", Status: http.StatusOK,
//			Setup: func(t *testing.T, tour *routeTour) tourRequest {
//				ask := tour.ask(t, tour.issue(t))
//				return tourRequest{Path: map[string]string{"id": ask}, As: tourPerson("alice")}
//			},
//			Missing: []tourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.AskNotFound}},
//		}}
//	}
//
// so a group adds a file and edits no shared literal. The tour fails while a mounted route has no
// step (every-route-has-a-step).

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"mime"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// tourRequest is the request a step sends.
type tourRequest struct {
	// Path is the value of each wildcard of the route's pattern.
	Path map[string]string
	// Query is the query the request carries; nil for none.
	Query url.Values
	// Body is a JSON body, any value json.Marshal takes, or a tourUpload for a multipart upload;
	// nil sends none.
	Body any
	// As is the credential the request carries.
	As tourCaller
	// Key is the Idempotency-Key the request carries where send is handed none, and empty for
	// none: a tourRefusal's change sets it to draw a refusal of the keyed layer, which holdRefusal
	// sends unkeyed (refusalKeyedStatusChange).
	Key string
	// Header is the request's own headers beside the ones send sets, such as the If-Match a
	// conditional write names; nil for none.
	Header http.Header
}

// tourUpload is a multipart upload's body: its fields, and its file.
type tourUpload struct {
	Fields      map[string]string
	Filename    string
	ContentType string
	Content     []byte
}

// tourMissing is one path value that names a stored object, with a value no object has, and the
// code its route answers that value with.
type tourMissing struct {
	Param string
	Value string
	Code  apicode.Code
}

// tourCaller is the credential a step's request carries: a person signed in at a browser
// (Login), a bearer token (Token: a personal token, the shared agent token), a broker-issued token
// (Token, with Broker, the key it is bound to, which proves it under DPoP), or none at all.
type tourCaller struct {
	Login  string
	Token  string
	Broker *brokerCaller
}

// tourPerson is login signed in at a browser, holding every scope.
func tourPerson(login string) tourCaller { return tourCaller{Login: login} }

// tourBearer is a bearer token.
func tourBearer(token string) tourCaller { return tourCaller{Token: token} }

// keepsItsAnswer reports whether param, a wildcard of route that request fills, names no object
// Dispatch stores, so a value no object has keeps today's answer rather than a 404 (ruling A,
// tourStep.Missing): a {session_id}, the {id} of an agent mark, the app-installation and
// forward-merge reads' {owner} and {repo}, and the snippet read's.
func keepsItsAnswer(route apiRoute, request tourRequest, param string) bool {
	switch {
	case param == "session_id":
		return true
	case param == "id" && route.Pattern == "/api/v2/me/marks/{kind}/{id}":
		return request.Path["kind"] == "agent"
	case param == "owner" || param == "repo":
		return strings.HasSuffix(route.Pattern, "/app-installation") || strings.HasSuffix(route.Pattern, "/forward-merge") ||
			strings.HasSuffix(route.Pattern, "/snippet")
	}
	return false
}

// withQueryValue is query with one more key and value, query itself left as it was.
func withQueryValue(query url.Values, key, value string) url.Values {
	with := url.Values{}
	for name, values := range query {
		with[name] = slices.Clone(values)
	}
	with.Add(key, value)
	return with
}

// The markdown of the tour's refusals of what a write puts into a document (tourRefusals): a check
// block carrying ci_check with no negative control, which breaks a rule of a check CI proves; an
// ask whose question holds a code block, which breaks an ask's content rule; and HTML, which is no
// Proof document.
const (
	tourCICheckBroken   = ":::check{#c1 ci_check=\"go-test\"}\nThe server builds at the head.\n:::\n"
	tourAskBlockBroken  = "Intro.\n\n:::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich?\n\n```\ncode\n```\n:::\n\nAfter.\n"
	tourMarkdownRefused = "<details>x</details>"
)

// tourStaleDocumentToken is a document token no document stands at, which a tourRefusal names as
// a write's precondition so the write holds to a token its document does not hold.
var tourStaleDocumentToken = "sha256:" + strings.Repeat("0", 64)

// withoutMembers is the JSON value body with each member paths names taken out (tourStep's
// ReplayMoves), and body itself where paths names none.
func withoutMembers(t *testing.T, body []byte, paths []string) json.RawMessage {
	t.Helper()
	if len(paths) == 0 {
		return body
	}
	var value any
	if err := json.Unmarshal(body, &value); err != nil {
		t.Fatalf("decode the answer %s: %v", body, err)
	}
	for _, path := range paths {
		value = withoutMember(value, strings.Split(path, "."))
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode the answer: %v", err)
	}
	return encoded
}

// withoutMember is value with the member path names taken out, every element of a list where a
// name is `*`; a path that names nothing value holds leaves it as it is.
func withoutMember(value any, path []string) any {
	switch node := value.(type) {
	case map[string]any:
		if len(path) == 1 {
			delete(node, path[0])
		} else if child, held := node[path[0]]; held {
			node[path[0]] = withoutMember(child, path[1:])
		}
	case []any:
		if path[0] == "*" && len(path) > 1 {
			for index := range node {
				node[index] = withoutMember(node[index], path[1:])
			}
		}
	}
	return value
}

// withUndeclaredMember is body with a member, zz_undeclared: a JSON object's
// member, or an upload's field.
func withUndeclaredMember(t *testing.T, body any) any {
	t.Helper()
	if upload, ok := body.(tourUpload); ok {
		upload.Fields = maps.Clone(upload.Fields)
		if upload.Fields == nil {
			upload.Fields = map[string]string{}
		}
		upload.Fields["zz_undeclared"] = "1"
		return upload
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode the request's body: %v", err)
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &members); err != nil {
		t.Fatalf("the step's body %s is no JSON object to add a member to", encoded)
	}
	members["zz_undeclared"] = json.RawMessage(`{"deep":[1]}`)
	return members
}

// declaredQueryKeys is every key a route whose query is query declares, read off its query tags
// (an embedded struct's own included), and session, which every /api/v2 route declares, sorted:
// what a refusal of an undeclared key names.
func declaredQueryKeys(query any) []string {
	keys := []string{"session"}
	var collect func(typ reflect.Type)
	collect = func(typ reflect.Type) {
		for index := range typ.NumField() {
			field := typ.Field(index)
			tag, tagged := field.Tag.Lookup("query")
			if field.Anonymous && !tagged && field.Type.Kind() == reflect.Struct {
				collect(field.Type)
				continue
			}
			if key, _, _ := strings.Cut(tag, ","); tagged {
				keys = append(keys, key)
			}
		}
	}
	if query != nil {
		collect(reflect.TypeOf(query))
	}
	slices.Sort(keys)
	return keys
}

// tourContract is the committed /api/v2 document (OpenAPIV2DocumentPath), compiled to hold
// answers to: an OpenAPI 3.1 document's schemas are JSON Schema 2020-12, so each response
// schema is compiled where it stands in the document, its references resolved within it.
type tourContract struct {
	location string
	document map[string]any
	compiler *jsonschema.Compiler
	compiled map[string]*jsonschema.Schema
}

// newTourContract reads the committed /api/v2 document, which the emitter's own test holds to what
// the emitter writes, so an answer is held to what the clients' types say.
func newTourContract(t *testing.T) *tourContract {
	t.Helper()
	location, err := filepath.Abs(filepath.Join("..", "..", "..", "..", "..", filepath.FromSlash(OpenAPIV2DocumentPath)))
	if err != nil {
		t.Fatal(err)
	}
	read, err := jsonschema.UnmarshalJSON(bytes.NewReader(committedOpenAPIOf(t, apiV2)))
	if err != nil {
		t.Fatalf("read the committed /api/v2 document: %v", err)
	}
	document, isObject := read.(map[string]any)
	if !isObject {
		t.Fatalf("the committed /api/v2 document is no JSON object")
	}
	compiler := jsonschema.NewCompiler()
	compiler.DefaultDraft(jsonschema.Draft2020)
	if err := compiler.AddResource(location, document); err != nil {
		t.Fatalf("load the committed /api/v2 document: %v", err)
	}
	return &tourContract{location: location, document: document, compiler: compiler, compiled: map[string]*jsonschema.Schema{}}
}

// hold holds one answer of route to the response its operation declares at the answer's status:
// a status the operation declares, no body where that response has no content, a content type it
// names, and for a body the document models, the schema that content type carries.
func (contract *tourContract) hold(t *testing.T, route apiRoute, response *httptest.ResponseRecorder) {
	t.Helper()
	method, status := strings.ToLower(route.Method), strconv.Itoa(response.Code)
	declared := openAPIAt(contract.document, "paths", route.Pattern, method, "responses", status)
	if declared == nil {
		t.Fatalf("answered %s, a status the document declares no response of %s %s at", status, route.Method, route.Pattern)
	}
	body := response.Body.Bytes()
	content, _ := declared["content"].(map[string]any)
	if content == nil {
		if len(body) > 0 {
			t.Fatalf("answered %s with the body %s, and the document declares none at that status", status, body)
		}
		return
	}
	mediaType, _, err := mime.ParseMediaType(response.Header().Get("Content-Type"))
	if err != nil {
		t.Fatalf("answered %s under the content type %q, which is no media type: %v", status, response.Header().Get("Content-Type"), err)
	}
	// The most specific key the answer's media type matches, as OpenAPI reads a response's content:
	// the type itself, then its range (text/*), then any type (*/*).
	key := ""
	for _, candidate := range []string{mediaType, strings.SplitN(mediaType, "/", 2)[0] + "/*", "*/*"} {
		if _, declared := content[candidate]; declared {
			key = candidate
			break
		}
	}
	named, held := content[key].(map[string]any)
	if !held {
		t.Fatalf("answered %s as %s, and the document declares %v at that status", status, mediaType, slices.Sorted(maps.Keys(content)))
	}
	if _, modelled := named["schema"]; !modelled {
		// Bytes Dispatch does not model: the document names their content type and nothing more.
		return
	}
	schema := contract.schemaAt(t, "paths", route.Pattern, method, "responses", status, "content", key, "schema")
	value, err := jsonschema.UnmarshalJSON(bytes.NewReader(body))
	if err != nil {
		t.Fatalf("answered %s %s, which is no JSON: %v", status, body, err)
	}
	if err := schema.Validate(value); err != nil {
		t.Errorf("the answer of %s %s at %s holds to no schema the document declares there:\n%v\nthe answer: %s",
			route.Method, route.Pattern, status, err, body)
	}
}

// schemaAt is the schema at path in the document, compiled once.
func (contract *tourContract) schemaAt(t *testing.T, path ...string) *jsonschema.Schema {
	t.Helper()
	var pointer strings.Builder
	for _, token := range path {
		pointer.WriteString("/" + url.PathEscape(strings.NewReplacer("~", "~0", "/", "~1").Replace(token)))
	}
	location := contract.location + "#" + pointer.String()
	if schema, compiled := contract.compiled[location]; compiled {
		return schema
	}
	schema, err := contract.compiler.Compile(location)
	if err != nil {
		t.Fatalf("compile the document's schema at %s: %v", pointer.String(), err)
	}
	contract.compiled[location] = schema
	return schema
}

// awaitRelayAndOutboxIdle waits until the relay beside the tour's server has settled every
// delivery intent of database and the outbox beside it has published every event it can publish
// now. Each settle writes its attempt, its intent, the receipt the attempt owes and that receipt's
// graph rows on the relay's own goroutine, and the outbox's record of each event it publishes
// writes the event's owed keys and the graph rows of what it reached, in one statement
// (dispatch://INFRA-7343). A fingerprint taken while either is still to come would read it as the
// write of the step between two fingerprints. The tour's listener delivers every send, so each
// intent settles; an event the outbox backed off past now, or one still pending its write, is no
// event it can publish now. Where no relay runs beside the server, the wait starts one
// (relayBesideOnce).
func awaitRelayAndOutboxIdle(t *testing.T, database *store.Store) {
	t.Helper()
	relayBesideOnce(t, database)
	testwait.Until(t, "every delivery intent of the tour settled and every event the outbox can publish now published (the pending intents, the unpublished events)", func() (string, bool) {
		var intents, events int
		if err := database.Pool.QueryRow(context.Background(), `
			select (select count(*) from delivery_intents where state = 'pending'),
			       (select count(*) from events
			        where published_at is null
			          and (payload ->> 'pending') is distinct from 'true'
			          and (next_attempt_at is null or next_attempt_at <= now()))
		`).Scan(&intents, &events); err != nil {
			t.Fatalf("count the pending delivery intents and the unpublished events: %v", err)
		}
		return fmt.Sprintf("%d intents, %d events", intents, events), intents == 0 && events == 0
	})
}
