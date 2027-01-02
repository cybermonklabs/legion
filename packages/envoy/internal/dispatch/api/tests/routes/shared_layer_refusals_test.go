//go:build testhooks

package routes_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	v2routes "github.com/sjawhar/envoy/internal/dispatch/routes/v2"
)

func problemText(t *testing.T, code apicode.Code, message string, members ...any) string {
	t.Helper()
	quoted := func(value any) string {
		encoded, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return string(encoded)
	}
	text := fmt.Sprintf(`{"type":%s,"title":%s,"status":%d,"detail":%s,"code":%s,"error":%s`, quoted(dispatchwire.ProblemType(code.Name())),
		quoted(code.Title()), code.Status(), quoted(message), quoted(code.Name()), quoted(message))
	for at := 0; at < len(members); at += 2 {
		text += "," + quoted(members[at]) + ":" + quoted(members[at+1])
	}
	return text + "}\n"
}

func querySchema(t *testing.T, route core.ApiRouteForTest) core.QuerySchema {
	t.Helper()
	schema, err := core.CompileV2Query(route.Query)
	if err != nil {
		t.Fatal(err)
	}
	return schema
}

func valueGivenTwice(t *testing.T, route core.ApiRouteForTest) (key, message string) {
	t.Helper()
	if !route.NoSession {
		return "session", "session is given 2 times; it names one session"
	}
	for _, field := range querySchema(t, route).Fields {
		if field.Kind == core.QueryOne || field.Kind == core.QueryOptional {
			return field.Key, field.Key + " is given 2 times; it takes one value"
		}
	}
	return "", ""
}

func followsTheCases(route core.ApiRouteForTest) bool {
	return route.AtInternal() || v2routes.FollowsTheCases(apptest.RouteName(route))
}

// TestEachV2RouteRefusesABadQueryInTheCodesThatItsFileKeeps sends every /api/v2 route that the
// decoder reads a value that does not fit and a query key that no route has. A route that follows the
// cases, as each address under /api/internal does, answers the code of the case and the name of the
// key. An old one, which v2routes names as such, answers each byte of before.
func TestEachV2RouteRefusesABadQueryInTheCodesThatItsFileKeeps(t *testing.T) {
	t.Parallel()
	served := &api.ServerForTest{Server: &core.Server{}}
	follow, old := 0, 0
	for _, route := range apptest.Table(false) {
		if route.Version != core.ApiV2ForTest || !route.Decoded() {
			continue
		}
		name := apptest.RouteName(route)
		handler := api.WithMountedRouteForTest(route, core.LoneCRWarnerForTest{}, api.ServerReadV2QueryForTest(served, usecases.MustV2DecoderForTest(route), func(http.ResponseWriter, *http.Request) {
			t.Errorf("%s: the handler ran", name)
		}))
		hold := func(query, want string) {
			response := httptest.NewRecorder()
			handler(response, httptest.NewRequest(route.Method, "/api/v2?"+query, nil))
			if response.Code != http.StatusBadRequest || response.Body.String() != want {
				t.Errorf("%s?%s answered %d %s, want 400 %s", name, query, response.Code, response.Body, want)
			}
		}

		declared := querySchema(t, route).Declared()
		if route.NoSession {
			declared = slices.DeleteFunc(declared, func(key string) bool { return key == "session" })
		}
		hold("zz_undeclared=1", problemText(t, apicode.QueryKeyUnknown,
			`this route does not declare the query key "zz_undeclared"; it declares `+strings.Join(declared, ", "), "key", "zz_undeclared", "declared", declared))
		key, message := valueGivenTwice(t, route)
		want := problemText(t, apicode.InvalidInput, message, "input", key)
		if !followsTheCases(route) {
			old++
			want = problemText(t, apicode.InvalidQuery, message)
		} else {
			follow++
		}
		if key != "" {
			hold(key+"=a&"+key+"=b", want)
		}
	}
	if follow == 0 || old == 0 {
		t.Errorf("%d routes follow the cases and %d are old, want some of each", follow, old)
	}
}

var unknownNames = map[string]apicode.Code{
	"artifacts/{id}":                  apicode.ArtifactNotFound,
	"asks/{id}":                       apicode.AskNotFound,
	"broadcasts/{id}":                 apicode.BroadcastNotFound,
	"comments/{id}":                   apicode.CommentNotFound,
	"definitions/{id}":                apicode.DefinitionNotFound,
	"issues/{key}":                    apicode.IssueNotFound,
	"priorities/{id}":                 apicode.PriorityNotFound,
	"projects/{key}":                  apicode.ProjectNotFound,
	"push-subscriptions/{id}":         apicode.PushSubscriptionNotFound,
	"reports/{receipt}":               apicode.RunReportMissing,
	"runs/{run}":                      apicode.RunReportMissing,
	"search-records/{id}":             apicode.SearchRecordNotFound,
	"tasks/{task}":                    apicode.RunReportMissing,
	"tokens/{id}":                     apicode.AgentTokenNotFound,
	"unsubscribe-requests/{event_id}": apicode.UnsubscribeRequestNotFound,

	"acks/{store}":                           {},
	"agents/{session_id}":                    {},
	"attestations/{generation}":              {},
	"issues/{key}/notices":                   {},
	"launches/{number}":                      {},
	"projects/{key}/fence":                   {},
	"pull-request-attestations/{generation}": {},
	"repositories/{owner}":                   {},
	"request-keys/{key}":                     {},
	"waits/{id}":                             {},
	"{attester}/{place}":                     {},
	"{generation}/{task}":                    {},
	"{owner}/{repo}":                         {},
	"{place}/{owner}":                        {},
	"{repo}/{number}":                        {},
	"{task}/{attester}":                      {},
}

func unknownName(t *testing.T, pattern, wildcard string) apicode.Code {
	t.Helper()
	before, after, _ := strings.Cut(pattern, "{"+wildcard+"}")
	name := path.Base(before) + "/{" + wildcard + "}"
	for _, at := range []string{name + after, name} {
		if code, listed := unknownNames[at]; listed {
			return code
		}
	}
	t.Errorf("%s: unknownNames does not say what an unknown %s answers", pattern, name)
	return apicode.Code{}
}

func unreadableMembers(typ reflect.Type, at string, depth int, inside func(member string) string) (bodies map[string]string) {
	bodies = map[string]string{}
	readsItself := func(typ reflect.Type) bool {
		return typ.Implements(reflect.TypeFor[json.Unmarshaler]()) || reflect.PointerTo(typ).Implements(reflect.TypeFor[json.Unmarshaler]())
	}
	if typ == nil || typ.Kind() != reflect.Struct || depth == 0 {
		return bodies
	}
	for field := range typ.Fields() {
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if field.Anonymous && name == "" {
			maps.Copy(bodies, unreadableMembers(field.Type, at, depth-1, inside))
			continue
		}
		if name == "" || name == "-" {
			continue
		}
		member, where, opened, closed := field.Type, at+name, strconv.Quote(name)+":", ""
		for !readsItself(member) && (member.Kind() == reflect.Pointer || member.Kind() == reflect.Slice) {
			if member.Kind() == reflect.Slice {
				where, opened, closed = where+"[0]", opened+"[", closed+"]"
			}
			member = member.Elem()
		}
		if !readsItself(member) {
			maps.Copy(bodies, unreadableMembers(member, where+".", depth-1, func(inner string) string { return inside(opened + "{" + inner + "}" + closed) }))
			continue
		}
		err := json.Unmarshal([]byte(`"~"`), reflect.New(member).Interface())
		if _, mistyped := errors.AsType[*json.UnmarshalTypeError](err); err != nil && !mistyped {
			bodies[where] = inside(opened + `"~"` + closed)
		}
	}
	return bodies
}

func unreadableBodies(route core.ApiRouteForTest) map[string]string {
	decoder := usecases.MustV2DecoderForTest(route)
	with := func(head string) func(string) string {
		return func(member string) string { return "{" + head + member + "}" }
	}
	bodies := map[string]string{}
	arms := func(chosenBy string) {
		for arm, typ := range route.Body.Arms {
			maps.Copy(bodies, unreadableMembers(typ, "", 5, with(fmt.Sprintf("%q:%q,", chosenBy, arm))))
		}
	}
	switch decoder.BodyKind {
	case core.BodyJSONForTest:
		return unreadableMembers(decoder.BodyType, "", 5, with(""))
	case core.BodyStateUnionForTest:
		arms("state")
	case core.BodyKindUnion:
		arms("kind")
	}
	return bodies
}

type badValue struct {
	what, query, wildcard, path, body, input string
	unknown                                  apicode.Code
}

func badValues(t *testing.T, route core.ApiRouteForTest) []badValue {
	t.Helper()
	fields := querySchema(t, route).Fields
	beside := func(key string) string {
		var rest string
		for _, field := range fields {
			if field.Required && field.Key != key {
				rest += "&" + field.Key + "=x"
			}
		}
		return rest
	}
	var values []badValue
	send := func(what, key, query string) {
		values = append(values, badValue{what: what, query: query + beside(key), input: key})
	}
	ofEachKind := func(key string) {
		send("a NUL character", key, key+"=%00")
		send("a byte that is not UTF-8", key, key+"=%ff")
	}
	if !route.NoSession {
		ofEachKind("session")
		send("two values", "session", "session=a&session=b")
	}
	if testserver.RowAnswersAsOf(route) {
		ofEachKind(core.AsOfParameterForTest)
		send("two values", core.AsOfParameterForTest, "as_of=2026-01-01T00:00:00Z&as_of=2026-01-01T00:00:00Z")
		send("a time that is none", core.AsOfParameterForTest, "as_of=yesterday")
	}
	for _, field := range fields {
		ofEachKind(field.Key)
		if field.Kind != core.QueryList && field.Kind != core.QueryFilterValue {
			send("two values", field.Key, field.Key+"=1&"+field.Key+"=1")
		}
		if field.Enum != nil || field.Kind == core.QueryLimit || field.Kind == core.QueryOffset || field.Scalar != nil && field.Scalar.Kind() != reflect.String {
			send("a value of another kind", field.Key, field.Key+"=~")
		}
	}
	for _, wildcard := range core.PatternWildcards(route.Pattern) {
		for what, sent := range map[string]string{"a NUL character": "\x00", "a byte that is not UTF-8": "\xff"} {
			value := badValue{what: what + " in the path", wildcard: wildcard, path: sent, query: strings.TrimPrefix(beside(""), "&"), unknown: unknownName(t, route.Pattern, wildcard)}
			if value.unknown.IsZero() {
				value.input = wildcard
			}
			values = append(values, value)
		}
	}
	for member, body := range unreadableBodies(route) {
		values = append(values, badValue{what: "a member that its type's own reader refuses", body: body, input: member})
	}
	return values
}

// TestEachRouteThatFollowsTheCasesNamesTheValueThatDoesNotFit sends each route that follows the cases,
// so each address under /api/internal too, one bad value of each kind that its query, its path and its
// body can hold. The code is the partner of several (apicode.Code.Partner), so the member input alone tells
// a program which value did not fit. A name in the path that cannot be stored is one that no thing has, and
// has the code of an unknown one, which the steps of the tour hold. The caller is one that the route admits,
// so no other layer refuses first, and a body goes to its decoder alone.
func TestEachRouteThatFollowsTheCasesNamesTheValueThatDoesNotFit(t *testing.T) {
	t.Parallel()
	options, probeOf := admittedProbes(t)
	_, _, _, served := testserver.NewRegisteredTestServer(t, options)
	walked, sent, unknown := 0, map[string]int{}, map[string]map[string]apicode.Code{}
	for _, route := range apptest.Table(false) {
		if route.Version != core.ApiV2ForTest || !route.Decoded() || !followsTheCases(route) {
			continue
		}
		walked++
		name := apptest.RouteName(route)
		method, pattern := route.KeyedAddress()
		names := map[string]apicode.Code{}
		unknown[method+" "+pattern] = names
		route.Handler = func(http.ResponseWriter, *http.Request) { t.Errorf("the handler of %s ran", name) }
		chain := api.ServerRouteHandlerForTest(served, route)
		decoder := api.WithMountedRouteForTest(route, core.LoneCRWarnerForTest{}, api.ServerReadV2BodyForTest(served, usecases.MustV2DecoderForTest(route), route.Handler))
		for _, value := range badValues(t, route) {
			request, want := probeOf(route, value.query), apicode.InvalidInput
			if value.path != "" {
				request.SetPathValue(value.wildcard, value.path)
			}
			if !value.unknown.IsZero() {
				want = value.unknown
				names[value.wildcard] = value.unknown
			}
			response := httptest.NewRecorder()
			if value.body == "" {
				chain.ServeHTTP(response, request)
			} else {
				request.Body, request.ContentLength = io.NopCloser(strings.NewReader(value.body)), int64(len(value.body))
				decoder(response, request)
			}
			refusal := apitest.DecodeBody[struct{ Code, Input string }](t, response)
			if response.Code != want.Status() || refusal.Code != want.Name() || refusal.Input != value.input {
				t.Errorf("%s with %s (%s%s%s): answered %d %s, want %d %s and the input %q",
					name, value.what, value.wildcard, value.query, value.body, response.Code, response.Body, want.Status(), want.Name(), value.input)
			}
			sent[value.what]++
		}
	}
	for _, step := range testserver.TourSteps() {
		names, follows := unknown[step.Route()]
		for _, missing := range step.Missing {
			if follows && missing.Code.Status() == http.StatusNotFound && names[missing.Param] != missing.Code {
				t.Errorf("%s answers %s for an unknown %s, and %q for one that cannot be stored", step.Route(), missing.Code.Name(), missing.Param, names[missing.Param].Name())
			}
		}
	}
	t.Logf("%d routes were sent %v", walked, sent)
	if walked == 0 || len(sent) < 8 {
		t.Errorf("%d routes were sent %v, want each kind of bad value", walked, sent)
	}
}

type refusedWrite struct {
	Title string `json:"title"`
	Place struct {
		Line int `json:"line"`
	} `json:"place"`
}

type refusedQuery struct {
	core.PageQueryForTest
	Pinned bool `query:"pinned"`
}

func oldAddresses(t *testing.T, method string) func() string {
	t.Helper()
	listed := slices.Concat(slices.Collect(maps.Keys(v2routes.RefusalFaults())), slices.Collect(maps.Keys(v2routes.Successors())))
	slices.Sort(listed)
	var old []string
	for _, route := range slices.Compact(listed) {
		if pattern, ofMethod := strings.CutPrefix(route, method+" /api/v2"); ofMethod && pattern != "" && !strings.Contains(pattern, "{") {
			old = append(old, pattern)
		}
	}
	return func() string {
		t.Helper()
		if len(old) == 0 {
			t.Fatalf("the folders of old routes have no further %s route without a parameter: delete what this test asks of an old address", method)
		}
		address := old[0]
		old = old[1:]
		return address
	}
}

func byAddress(route, follows, old string) string {
	if v2routes.FollowsTheCases(route) {
		return follows
	}
	return old
}

// TestEachSharedLayerRefusesInTheCodesOfTheAddressCalled sends one wrong request to two made-up
// routes that differ in their address alone: one at an address that no folder of old routes has, and one at
// the address of an old route.
func TestEachSharedLayerRefusesInTheCodesOfTheAddressCalled(t *testing.T) {
	t.Parallel()
	_, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Register: apptest.RegisterModules})
	mux := http.NewServeMux()
	serve := func(pattern string, change func(*core.RouteRowForTest)) {
		row := testserver.MadeUpRow()
		row.Pattern = pattern
		change(&row)
		row.Handler = func(http.ResponseWriter, *http.Request) { t.Errorf("the handler of %s ran", pattern) }
		route := testserver.MadeUpV2Route(row)
		mux.Handle(apptest.RouteName(route), api.ServerRouteHandlerForTest(served, route))
	}
	type addresses struct{ follows, old string }
	oldWrite := oldAddresses(t, http.MethodPost)
	reads := addresses{"/handoffs", oldAddresses(t, http.MethodGet)()}
	writes := addresses{"/nodes", oldWrite()}
	states := addresses{"/results", oldWrite()}
	kinds := addresses{"/comments", oldWrite()}
	uploads := addresses{"/artifacts", oldWrite()}
	for _, pattern := range []string{reads.follows, reads.old} {
		serve(pattern, func(row *core.RouteRowForTest) {
			row.Query, row.Read.AsOf = refusedQuery{}, core.AsOfAnswersForTest
		})
	}
	arms := map[string]reflect.Type{"written": reflect.TypeFor[refusedWrite]()}
	for at, body := range map[addresses]core.RequestBodyForTest{
		writes:  {Kind: core.BodyJSONForTest, Type: refusedWrite{}},
		states:  {Kind: core.BodyStateUnionForTest, Arms: arms},
		kinds:   {Kind: core.BodyKindUnion, Arms: arms},
		uploads: {Kind: core.BodyUploadForTest, Type: refusedWrite{}},
	} {
		for _, pattern := range []string{at.follows, at.old} {
			serve(pattern, func(row *core.RouteRowForTest) {
				row.Method, row.Kind, row.Body, row.List = http.MethodPost, core.KindComputationForTest, body, core.ListBoundsForTest{}
			})
		}
	}

	read := func(query string) func(string) *http.Request {
		return func(pattern string) *http.Request { return httptest.NewRequest(http.MethodGet, pattern+"?"+query, nil) }
	}
	write := func(body string) func(string) *http.Request {
		return func(pattern string) *http.Request {
			request := httptest.NewRequest(http.MethodPost, pattern, strings.NewReader(body))
			request.Header.Set("Content-Type", "application/json")
			return request
		}
	}
	form := func(fill func(*multipart.Writer) error) func(string) *http.Request {
		return func(pattern string) *http.Request {
			var body bytes.Buffer
			writer := multipart.NewWriter(&body)
			if err := errors.Join(fill(writer), writer.Close()); err != nil {
				t.Fatal(err)
			}
			request := httptest.NewRequest(http.MethodPost, pattern, &body)
			request.Header.Set("Content-Type", writer.FormDataContentType())
			return request
		}
	}
	twoFiles := func(writer *multipart.Writer) error {
		_, first := writer.CreateFormFile("file", "one.txt")
		_, second := writer.CreateFormFile("file", "two.txt")
		return errors.Join(first, second)
	}
	presentTime := regexp.MustCompile(`present time, \S+:`)
	atAnyTime := func(body string) string { return presentTime.ReplaceAllString(body, "present time:") }
	for _, refusal := range []struct {
		name    string
		at      addresses
		request func(pattern string) *http.Request
		before  apicode.Code
		message string
		input   string
	}{
		{"a query that does not decode", reads, read("pinned=%zz"), apicode.InvalidQuery,
			`the query is no query string the decoder can read: invalid URL escape "%zz"`, ""},
		{"a query value of another kind", reads, read("pinned=perhaps"), apicode.InvalidQuery, "", "pinned"},
		{"a limit past its bound", reads, read("limit=201"), apicode.InvalidLimit, "limit must be one integer from 1 to 200", "limit"},
		{"an offset that is no number", reads, read("offset=x"), apicode.InvalidOffset, "offset must be one integer of 0 or more", "offset"},
		{"a NUL character in a query value", reads, read("session=%00"), apicode.NULCharacter,
			"query parameter session holds a NUL character (U+0000) at character 1, which Dispatch cannot store", "session"},
		{"a query value that is not UTF-8", reads, read("session=%ff"), apicode.InvalidUTF8,
			"query parameter session holds a byte that is not UTF-8 (0xFF) at character 1, which Dispatch cannot store", "session"},
		{"an as_of that is no time", reads, read("as_of=yesterday"), apicode.InvalidAsOf, "", "as_of"},
		{"an as_of that does not decode", reads, read("as_of=%zz"), apicode.InvalidAsOf,
			`as_of: the query names as_of and does not decode (invalid URL escape "%zz"): send a query in which each pair decodes`, "as_of"},
		{"two as_of", reads, read("as_of=2026-01-01T00:00:00Z&as_of=2026-01-01T00:00:00Z"), apicode.InvalidAsOf,
			"as_of is in the request 2 times: send one as_of", "as_of"},
		{"an as_of to come", reads, read("as_of=2999-01-01T00:00:00Z"), apicode.InvalidAsOf, "", "as_of"},
		{"a body that is no JSON", writes, write(`{`), apicode.InvalidJSON, "invalid JSON body: unexpected EOF", ""},
		{"two JSON values", writes, write(`{}{}`), apicode.InvalidJSON, "request body must contain one JSON value", ""},
		{"a member of another kind", writes, write(`{"title":7}`), apicode.InvalidJSON, "invalid JSON body: title takes a string, not a number", "title"},
		{"a member inside a member", writes, write(`{"place":{"line":"x"}}`), apicode.InvalidJSON, "", "place.line"},
		{"a NUL character in a member", writes, write(`{"title":"\u0000"}`), apicode.NULCharacter,
			"title holds a NUL character (U+0000) at character 1, which Dispatch cannot store", "title"},
		{"a state that is none", states, write(`{"state":"burnt"}`), apicode.StateInvalid, "state must be one of written", "state"},
		{"a kind that is none", kinds, write(`{"kind":"burnt"}`), apicode.InvalidKind, "kind must be one of written", "kind"},
		{"an upload with no parts", uploads, func(pattern string) *http.Request {
			request := httptest.NewRequest(http.MethodPost, pattern, strings.NewReader("no parts"))
			request.Header.Set("Content-Type", "multipart/form-data")
			return request
		}, apicode.InvalidBody, "", ""},
		{"a field given twice", uploads, form(func(writer *multipart.Writer) error {
			return errors.Join(writer.WriteField("title", "one"), writer.WriteField("title", "two"))
		}), apicode.InvalidBody, "the upload's field title is given 2 times; it takes one value", "title"},
		{"a field that is no JSON value", uploads, form(func(writer *multipart.Writer) error { return writer.WriteField("place", "{") }),
			apicode.InvalidBody, "the upload's field place holds no JSON value", "place"},
		{"a field of another kind", uploads, form(func(writer *multipart.Writer) error { return writer.WriteField("place", `{"line":"x"}`) }),
			apicode.InvalidBody, "", "place.line"},
		{"two files", uploads, form(twoFiles), apicode.InvalidBody, "", "file"},
	} {
		t.Run(refusal.name, func(t *testing.T) {
			t.Parallel()
			ask := func(pattern string) *httptest.ResponseRecorder {
				request := refusal.request("/api/v2" + pattern)
				request.Header.Set("X-Dispatch-User", "alice")
				response := httptest.NewRecorder()
				mux.ServeHTTP(response, request)
				return response
			}
			before, now := ask(refusal.at.old), ask(refusal.at.follows)
			message := refusal.message
			if message == "" {
				_, message = testserver.RefusalOf(t, before)
				t.Logf("the message is %q", message)
			}
			if want := atAnyTime(problemText(t, refusal.before, message)); atAnyTime(before.Body.String()) != want {
				t.Errorf("an old address answered %d %s, want %s", before.Code, before.Body, want)
			}
			var members []any
			if refusal.input != "" {
				members = []any{"input", refusal.input}
			}
			if want := atAnyTime(problemText(t, apicode.InvalidInput, message, members...)); now.Code != http.StatusBadRequest || atAnyTime(now.Body.String()) != want {
				t.Errorf("an address that follows answered %d %s, want 400 %s", now.Code, now.Body, want)
			}
		})
	}

	t.Run("a body past its bound has one code at both", func(t *testing.T) {
		t.Parallel()
		for _, at := range []addresses{writes, uploads} {
			for _, pattern := range []string{at.follows, at.old} {
				request := write(`{}`)("/api/v2" + pattern)
				request.Header.Set("X-Dispatch-User", "alice")
				request.Header.Set(contracts.IdempotencyKeyHeader, "past-its-bound")
				request.ContentLength = 1 << 40
				response := httptest.NewRecorder()
				mux.ServeHTTP(response, request)
				if code, text := testserver.RefusalOf(t, response); response.Code != http.StatusRequestEntityTooLarge || code != "REQUEST_TOO_LARGE" {
					t.Errorf("POST /api/v2%s answered %d %s %q, want 413 REQUEST_TOO_LARGE", pattern, response.Code, code, text)
				}
			}
		}
	})

	t.Run("a body that finds no room has one code at both", func(t *testing.T) {
		t.Parallel()
		bodies := api.ServerLargeBodiesForTest(served)
		leave, err := bodies.Enter(t.Context(), core.LargeBodyRoom)
		if err != nil {
			t.Fatalf("fill the room: %v", err)
		}
		t.Cleanup(leave)
		bodies.Wait = time.Millisecond
		for _, pattern := range []string{writes.follows, writes.old} {
			request := write("{}" + strings.Repeat(" ", core.LargeBodyBytes))("/api/v2" + pattern)
			request.Header.Set("X-Dispatch-User", "alice")
			response := httptest.NewRecorder()
			mux.ServeHTTP(response, request)
			if code, text := testserver.RefusalOf(t, response); response.Code != http.StatusServiceUnavailable || code != "REQUEST_BODIES_BUSY" {
				t.Errorf("POST /api/v2%s answered %d %s %q, want 503 REQUEST_BODIES_BUSY", pattern, response.Code, code, text)
			}
		}
	})
}

// TestAServedRouteRefusesInTheCodesOfItsOwnAddress sends the whole server what its shared layers
// refuse, and reads inside a read of several records: the address of the single read decides its
// codes, whatever route carries it.
func TestAServedRouteRefusesInTheCodesOfItsOwnAddress(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	ask := func(method, target string, body io.Reader) *httptest.ResponseRecorder {
		request := httptest.NewRequest(method, target, body)
		request.Header.Set("X-Dispatch-User", "alice")
		response := httptest.NewRecorder()
		tour.Handler.ServeHTTP(response, request)
		return response
	}
	const pathText = "path parameter id holds a NUL character (U+0000) at character 1, which Dispatch cannot store"
	const sessionText = "session is given 2 times; it names one session"
	twoSessions := func(pattern string) string {
		return byAddress("GET /api/v2"+pattern, problemText(t, apicode.InvalidInput, sessionText, "input", "session"), problemText(t, apicode.InvalidQuery, sessionText))
	}
	for _, row := range []struct{ target, want string }{
		{"/api/v2/broadcasts/%00", problemText(t, apicode.BroadcastNotFound, pathText)},
		{"/api/v2/comments/%00/followers", byAddress("GET /api/v2/comments/{id}/followers", problemText(t, apicode.CommentNotFound, pathText), problemText(t, apicode.NULCharacter, pathText))},
		{"/api/v2/issues/NONE-1?session=a&session=b", twoSessions("/issues/{key}")},
		{"/api/v2/asks?session=a&session=b", twoSessions("/asks")},
		{"/api/v2/issues/NONE-1/tree?session=a&session=b", twoSessions("/issues/{key}/tree")},
	} {
		if response := ask(http.MethodGet, row.target, nil); !strings.Contains(row.want, fmt.Sprintf(`"status":%d,`, response.Code)) || response.Body.String() != row.want {
			t.Errorf("GET %s answered %d %s, want %s", row.target, response.Code, response.Body, row.want)
		}
	}

	for _, target := range []string{"/api/v2/priorities/" + uuid.NewString(), "/api/v2/artifacts/" + uuid.NewString() + "/subscribers/session-layer"} {
		response := ask(http.MethodDelete, target, bytes.NewReader(bytes.Repeat([]byte(" "), 3<<20)))
		if code, text := testserver.RefusalOf(t, response); response.Code != http.StatusRequestEntityTooLarge || code != "REQUEST_TOO_LARGE" {
			t.Errorf("DELETE %s with a body past its bound answered %d %s %q, want 413 REQUEST_TOO_LARGE", target, response.Code, code, text)
		}
	}

	single := []struct{ read, want string }{
		{"/api/v2/asks/none?session=a&session=b", twoSessions("/asks/{id}")},
		{"/api/v2/references?session=a&session=b", twoSessions("/references")},
	}
	query := url.Values{}
	for _, row := range single {
		query.Add("read", row.read)
	}
	answered := apitest.DecodeBody[struct {
		Items []graph.ReferenceRead `json:"items"`
	}](t, ask(http.MethodGet, "/api/v2/reference-reads?"+query.Encode(), nil))
	if len(answered.Items) != len(single) {
		t.Fatalf("answered %d single reads, want %d", len(answered.Items), len(single))
	}
	for index, row := range single {
		if body := string(answered.Items[index].Body) + "\n"; body != row.want {
			t.Errorf("the single read %s answered %s, want %s", row.read, body, row.want)
		}
	}
	if response := ask(http.MethodGet, "/api/v2/reference-reads?session=a&session=b&read=/api/v2/asks/none", nil); response.Body.String() != twoSessions("/reference-reads") {
		t.Errorf("the read of several records answered %d %s, want the code of its own address", response.Code, response.Body)
	}
}

// TestTheDocumentNamesTheCodesThatTheSharedLayersAnswer reads what the documents say of each
// /api/v2 route that the decoder reads: INVALID_INPUT for one that follows the cases, as each
// address under /api/internal does, and the codes of before for an old one, beside INVALID_INPUT where
// its row declares it.
func TestTheDocumentNamesTheCodesThatTheSharedLayersAnswer(t *testing.T) {
	t.Parallel()
	_, public := testserver.ReadOpenAPI(t, core.ApiV2ForTest)
	mux := http.NewServeMux()
	api.RegisterForTest(mux, t.Context(), core.Deps{TestHooks: core.TestHooks{Enabled: true}})
	internal := httptest.NewRecorder()
	mux.ServeHTTP(internal, httptest.NewRequest(http.MethodGet, requestkit.OpenAPIInternalPath, nil))
	programs := apitest.DecodeBody[apitest.OpenAPIDocumentForTest](t, internal)
	for _, route := range apptest.Table(false) {
		if route.Version != core.ApiV2ForTest || !route.Decoded() {
			continue
		}
		name, document := apptest.RouteName(route), public
		if route.AtInternal() {
			document = programs
		}
		operation, documented := document.Paths[route.Pattern][strings.ToLower(route.Method)]
		if !documented {
			t.Errorf("the document has no operation %s", name)
			continue
		}
		old := !followsTheCases(route)
		_, before := operation.RefusalCodes[apicode.NULCharacter.Name()]
		_, now := operation.RefusalCodes[apicode.InvalidInput.Name()]
		declared := slices.ContainsFunc(route.Refusals, func(refusal apicode.Refusal) bool { return refusal.Code.Name() == apicode.InvalidInput.Name() })
		if before != old || now != (!old || declared || route.ReadsStrictly()) {
			t.Errorf("%s: its document names %s: %t, and %s: %t; it is an old route: %t, its row declares %[4]s: %[7]t, and it reads a body strictly where it is asked: %[8]t",
				name, apicode.NULCharacter, before, apicode.InvalidInput, now, old, declared, route.ReadsStrictly())
		}
		if !old && strings.Contains(operation.Description, contracts.DispatchInvalidAsOf) {
			t.Errorf("%s: its description names %s, which it does not answer", name, contracts.DispatchInvalidAsOf)
		}
	}
}
