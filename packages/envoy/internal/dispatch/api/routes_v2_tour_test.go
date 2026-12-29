package api

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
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
	"time"

	"github.com/google/uuid"
	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

type tourStep struct {
	Method            string
	Pattern           string
	Name              string
	Setup             func(t *testing.T, tour *routeTour) tourRequest
	SetupIsolated     func(t *testing.T) (*routeTour, tourRequest)
	Status            int
	Missing           []tourMissing
	NoCredential      apicode.Code
	ReplayMoves       []string
	RefusesUndeclared bool
	UndeclaredCode    apicode.Code
	// Unowned is whether the step reads or writes a session that no project holds, which a caller sees
	// only where no project is private (package access).
	Unowned bool
	// File is the file that adds the step (addTourSteps).
	File string
	// Compared is whether the side-by-side run alone sends the step (comparedAlone).
	Compared bool
}

type tourRequest struct {
	Path   map[string]string
	Query  url.Values
	Body   any
	As     tourCaller
	Key    string
	Header http.Header
}

type tourMissing struct {
	Param string
	Value string
	Code  apicode.Code
	As    func(*testing.T, *routeTour, string) tourCaller
}

func (missing tourMissing) naming(t *testing.T, tour *routeTour, route apiRoute, request tourRequest) tourRequest {
	t.Helper()
	request.Path = maps.Clone(request.Path)
	request.Path[missing.Param] = missing.Value
	if missing.As != nil {
		request.As = missing.As(t, tour, missing.Value)
	}
	if body, ok := request.Body.(map[string]any); ok && judgesItsWriterByBody(route.Caller.Kind) && missing.Param == "key" {
		body = maps.Clone(body)
		body["actor"] = map[string]any{"kind": "session", "id": legionDaemonSessionOf(missing.Value)}
		request.Body = body
	}
	return request
}

func judgesItsWriterByBody(kind callerKind) bool {
	switch kind {
	case callerLegionDaemon, callerRoleHolderDaemon, callerStepWriter, callerIssuePlan:
		return true
	}
	return false
}

type tourCaller struct {
	Login  string
	Token  string
	Broker *brokerCaller
	Cookie *http.Cookie
}

type tourUpload struct {
	Fields      map[string]string
	Filename    string
	ContentType string
	Content     []byte
}

func tourPerson(login string) tourCaller { return tourCaller{Login: login} }

func tourBearer(token string) tourCaller { return tourCaller{Token: token} }

func (tour *routeTour) send(t *testing.T, route apiRoute, request tourRequest, key string) *httptest.ResponseRecorder {
	t.Helper()
	return tour.serve(tour.request(t, route, request, key))
}

func (tour *routeTour) request(t *testing.T, route apiRoute, request tourRequest, key string) *http.Request {
	t.Helper()
	target := route.Pattern
	for _, name := range PatternWildcards(route.Pattern) {
		value, named := request.Path[name]
		if !named {
			t.Fatalf("the request names no {%s} of %s", name, route.Pattern)
		}
		target = strings.Replace(target, "{"+name+"}", url.PathEscape(value), 1)
		target = strings.Replace(target, "{"+name+"...}", value, 1)
	}
	if len(request.Query) > 0 {
		target += "?" + request.Query.Encode()
	}
	var body io.Reader
	contentType := "application/json"
	switch sent := request.Body.(type) {
	case nil:
	case tourUpload:
		upload, uploadType, err := apitest.MultipartUpload(sent.Fields, sent.Filename, sent.ContentType, sent.Content)
		if err != nil {
			t.Fatal(err)
		}
		body, contentType = upload, uploadType
	default:
		encoded, err := json.Marshal(sent)
		if err != nil {
			t.Fatalf("encode the request's body: %v", err)
		}
		body = bytes.NewBuffer(encoded)
	}
	sending := httptest.NewRequest(route.Method, target, body)
	sending.Header.Set("Content-Type", contentType)
	for name, values := range request.Header {
		for _, value := range values {
			sending.Header.Add(name, value)
		}
	}
	if request.As.Login != "" {
		sending.Header.Set("X-Dispatch-User", request.As.Login)
	}
	if request.As.Cookie != nil {
		sending.AddCookie(request.As.Cookie)
	}
	switch {
	case request.As.Token != "" && request.As.Broker != nil:
		signed := request.As.Broker.caller.Signed(t, route.Method, testServerURL+target, request.As.Token)
		sending.Header.Set("Authorization", signed.Header.Get("Authorization"))
		sending.Header.Set("DPoP", signed.Header.Get("DPoP"))
	case request.As.Token != "":
		sending.Header.Set("Authorization", "Bearer "+request.As.Token)
	}
	if key := cmp.Or(key, request.Key); key != "" {
		sending.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	return sending
}

func (tour *routeTour) serve(sending *http.Request) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	tour.handler.ServeHTTP(response, sending)
	return response
}

func (tour *routeTour) stepRoute(t *testing.T, step tourStep) apiRoute {
	t.Helper()
	return tour.requireMounted(t, step.Method, step.Pattern)
}

func v2BoundRoutes(table []apiRoute) map[string]apiRoute {
	routes := map[string]apiRoute{}
	for _, route := range table {
		if route.v2Bound() {
			routes[route.Method+" "+route.Pattern] = route
		}
	}
	return routes
}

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

func withQueryValue(query url.Values, key, value string) url.Values {
	with := url.Values{}
	for name, values := range query {
		with[name] = slices.Clone(values)
	}
	with.Add(key, value)
	return with
}

const (
	tourCICheckBroken   = ":::check{#c1 ci_check=\"go-test\"}\nThe server builds at the head.\n:::\n"
	tourAskBlockBroken  = "Intro.\n\n:::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich?\n\n```\ncode\n```\n:::\n\nAfter.\n"
	tourMarkdownRefused = "<details>x</details>"
)

var tourStaleDocumentToken = "sha256:" + strings.Repeat("0", 64)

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

type tourContract struct {
	location string
	document map[string]any
	compiler *jsonschema.Compiler
	compiled map[string]*jsonschema.Schema
}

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

func awaitRelayAndOutboxIdle(t *testing.T, database *store.Store) {
	t.Helper()
	ensureRelayBeside(t, database)
	testwait.Until(t, "every delivery intent of the tour settled and every event the outbox can publish now published (the pending intents, the unpublished events)", func() (string, bool) {
		var intents, events int
		var hold string
		if err := database.Pool.QueryRow(context.Background(), `
			select (select count(*) from delivery_intents where state = 'pending'),
			       (select count(*) from events
			        where published_at is null
			          and (payload ->> 'pending') is distinct from 'true'
			          and (next_attempt_at is null or next_attempt_at <= now())),
			       coalesce((select format('%s until %s (database now %s)', holder, expires_at, now())
			                 from duty_holds where name = 'dispatch-outbox'), 'none')
		`).Scan(&intents, &events, &hold); err != nil {
			t.Fatalf("count the pending delivery intents and the unpublished events: %v", err)
		}
		return fmt.Sprintf("%d intents, %d events, publisher hold %s", intents, events, hold), intents == 0 && events == 0
	})
}

func TestATourDrainKeepsItsRelayAcrossLeafTestsAndAnUnownedHold(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: pastTheRun})
	heldIssue := createInteractionIssue(t, handler, "HELD", "A tour drain behind an unowned publisher hold", "A spec")
	holder := uuid.New()
	var expires time.Time
	if err := database.Pool.QueryRow(t.Context(), `
		insert into duty_holds (name, holder, expires_at)
		values ('dispatch-outbox', $1, clock_timestamp() + interval '6 seconds')
		returning expires_at
	`, holder).Scan(&expires); err != nil {
		t.Fatalf("write an unowned publisher hold: %v", err)
	}
	var unpublished int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from events where published_at is null`).Scan(&unpublished); err != nil {
		t.Fatalf("read the events the drain must publish: %v", err)
	}
	if unpublished == 0 {
		t.Fatal("the drain has no unpublished event, so the unowned hold would prove nothing")
	}
	awaitRelayAndOutboxIdle(t, database)
	var publisher uuid.UUID
	var afterExpiry, replaced bool
	if err := database.Pool.QueryRow(t.Context(), `
		select clock_timestamp() >= $1, holder <> $2, holder
		from duty_holds where name = 'dispatch-outbox'
	`, expires, holder).Scan(&afterExpiry, &replaced, &publisher); err != nil {
		t.Fatalf("read the publisher's takeover: %v", err)
	}
	t.Run("takes over after the unowned hold lapses", func(t *testing.T) {
		if !afterExpiry || !replaced {
			t.Fatalf("the drain ended after the hold lapsed=%t, with another publisher holding=%t, want both", afterExpiry, replaced)
		}
		if unpublished := unpublishedEvents(t, database, heldIssue.Key); unpublished != 0 {
			t.Fatalf("the held issue still has %d unpublished events", unpublished)
		}
	})
	t.Run("publishes the next leaf's events on the same relay", func(t *testing.T) {
		nextIssue := createInteractionIssue(t, handler, "NEXT", "The next tour leaf still has a publisher", "A spec")
		awaitRelayAndOutboxIdle(t, database)
		if unpublished := unpublishedEvents(t, database, nextIssue.Key); unpublished != 0 {
			t.Fatalf("the next issue still has %d unpublished events", unpublished)
		}
		var current uuid.UUID
		if err := database.Pool.QueryRow(t.Context(), `select holder from duty_holds where name = 'dispatch-outbox'`).Scan(&current); err != nil {
			t.Fatalf("read the next leaf's publisher: %v", err)
		}
		if current != publisher {
			t.Fatalf("the next leaf's publisher is %s, want the same publisher %s", current, publisher)
		}
	})
}
