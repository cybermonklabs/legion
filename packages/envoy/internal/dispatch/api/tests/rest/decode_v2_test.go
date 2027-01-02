//go:build testhooks

package rest_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type widgetQuery struct {
	core.PageQueryForTest
	Project []string                    `query:"project"`
	Pinned  bool                        `query:"pinned"`
	Issue   routing.QueryFilter[string] `query:"issue"`
	Sort    routing.QuerySort           `query:"sort" enum:"priority,updated_at" default:"-updated_at"`
	Include []string                    `query:"include,comma" enum:"thread,mark"`
	From    *time.Time                  `query:"from"`
	Days    int                         `query:"days" default:"7" min:"1" max:"30"`
	State   string                      `query:"state" enum:"open,closed" default:"open"`
}

var widgetQueryDeclares = []string{"days", "from", "include", "issue", "limit", "offset", "pinned", "project", "session", "sort", "state"}

type widgetAnswered struct {
	State string `json:"state"`
	Text  string `json:"text"`
}

type widgetUpload struct {
	Name    string  `json:"name"`
	Summary *string `json:"summary"`
}

func widgetListRoute(bounds routing.ListBounds) core.ApiRouteForTest {
	row := testserver.MadeUpRow()
	row.Query, row.List = widgetQuery{}, bounds
	return testserver.MadeUpV2Route(row)
}

func decodeQuery(t *testing.T, route core.ApiRouteForTest, target string) (widgetQuery, error) {
	t.Helper()
	request, err := api.DecodeV2RequestForTest(httptest.NewRequest(http.MethodGet, target, nil), route)
	if err != nil {
		return widgetQuery{}, err
	}
	return core.V2QueryForTest[widgetQuery](request), nil
}

func refusalCodeOf(err error) string {
	var refusal *apicode.Refused
	if errors.As(err, &refusal) {
		return refusal.Code.Name()
	}
	var unknown *requestkit.QueryKeyUnknownErrorForTest
	if errors.As(err, &unknown) {
		return apicode.QueryKeyUnknown.Name()
	}
	return ""
}

func assertQueryRefused(t *testing.T, route core.ApiRouteForTest, target string, code apicode.Code, names ...string) {
	t.Helper()
	_, err := decodeQuery(t, route, target)
	if refusalCodeOf(err) != code.Name() {
		t.Fatalf("%s: decoded with %v, want %s", target, err, code.Name())
	}
	for _, name := range names {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("%s: refused %q, which does not name %q", target, err.Error(), name)
		}
	}
}

func TestTheV2DecoderRefusesAnUndeclaredKey(t *testing.T) {
	t.Parallel()
	route := widgetListRoute(routing.ListBounds{})
	_, err := decodeQuery(t, route, "/api/v2/widgets?project=A&zz_undeclared=1&pinned=perhaps")
	var unknown *requestkit.QueryKeyUnknownErrorForTest
	if !errors.As(err, &unknown) || requestkit.QueryKeyUnknownErrorKeyForTest(unknown) != "zz_undeclared" || !slices.Equal(requestkit.QueryKeyUnknownErrorDeclaredForTest(unknown), widgetQueryDeclares) {
		t.Fatalf("decoded with %#v, want the key zz_undeclared refused, naming %v", err, widgetQueryDeclares)
	}

	request := api.WithAPIVersionForTest(core.ApiV2ForTest, func(w http.ResponseWriter, r *http.Request) {
		api.ServerWriteV2DecodeErrorForTest((&api.ServerForTest{Server: &core.Server{}}), w, r, err)
	})
	response := httptest.NewRecorder()
	request(response, httptest.NewRequest(http.MethodGet, "/api/v2/widgets?zz_undeclared=1", nil))
	body := apitest.DecodeBody[routing.QueryKeyUnknownBody](t, response)
	if response.Code != http.StatusBadRequest || body.Code != "QUERY_KEY_UNKNOWN" || body.Key != "zz_undeclared" ||
		!slices.Equal(body.Declared, widgetQueryDeclares) || body.Error == "" {
		t.Fatalf("answered %d %s, want 400 {code: QUERY_KEY_UNKNOWN, error, key, declared}", response.Code, response.Body.String())
	}

	bare := testserver.MadeUpRow()
	bare.List = routing.ListBounds{}
	_, err = decodeQuery(t, testserver.MadeUpV2Route(bare), "/api/v2/widgets?session=s-1&limit=5")
	if !errors.As(err, &unknown) || requestkit.QueryKeyUnknownErrorKeyForTest(unknown) != "limit" || !slices.Equal(requestkit.QueryKeyUnknownErrorDeclaredForTest(unknown), []string{"session"}) {
		t.Fatalf("a route with no query read limit: %#v, want it refused, naming session alone", err)
	}
}

func TestTheV2DecoderReadsWhatTheRowDeclares(t *testing.T) {
	t.Parallel()
	route := widgetListRoute(routing.ListBounds{Default: 20, Max: 100})
	target := "/api/v2/widgets?project=A&project=B&pinned=true&issue=ACME-7&sort=priority&include=thread,mark" +
		"&from=2026-11-17T09:00:00%2B01:00&days=30&state=closed&limit=10&offset=40&session=%20s-1%20"
	request, err := api.DecodeV2RequestForTest(httptest.NewRequest(http.MethodGet, target, nil), route)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	got := core.V2QueryForTest[widgetQuery](request)
	from := time.Date(2026, 11, 17, 8, 0, 0, 0, time.UTC)
	want := widgetQuery{
		PageQueryForTest: core.PageQueryForTest{Limit: 10, Offset: 40},
		Project:          []string{"A", "B"}, Pinned: true,
		Issue: routing.QueryFilter[string]{Set: true, Value: "ACME-7"},
		Sort:  routing.QuerySort{Field: "priority"}, Include: []string{"thread", "mark"},
		From: &from, Days: 30, State: "closed",
	}
	if got.From == nil || !got.From.Equal(from) {
		t.Fatalf("from = %v, want %v", got.From, from)
	}
	got.From = want.From
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("decoded %+v, want %+v", got, want)
	}
	request.URL.RawQuery = "session=another"
	if session := core.RequestSessionForTest(request); session != "s-1" {
		t.Fatalf("session = %q; want s-1 trimmed, read by the decoder", session)
	}
	undecoded := httptest.NewRequest(http.MethodGet, "/api/v1/widgets?session=%20s-2%20", nil)
	if session := core.RequestSessionForTest(undecoded); session != "s-2" {
		t.Fatalf("session of a request the decoder did not read = %q; want s-2 trimmed, read off the raw query", session)
	}

	empty, err := decodeQuery(t, route, "/api/v2/widgets")
	if err != nil {
		t.Fatalf("decode an empty query: %v", err)
	}
	if empty.Limit != 20 || empty.Offset != 0 || empty.Sort != (routing.QuerySort{Field: "updated_at", Descending: true}) ||
		empty.Days != 7 || empty.State != "open" || empty.Issue.Set || empty.From != nil || empty.Project != nil || empty.Pinned {
		t.Fatalf("an empty query decoded as %+v, want every default", empty)
	}
}

func TestTheV2DecoderRefusesARepeatedScalar(t *testing.T) {
	t.Parallel()
	route := widgetListRoute(routing.ListBounds{})
	assertQueryRefused(t, route, "/api/v2/widgets?state=open&state=closed", apicode.InvalidQuery, "state", "one value")
	assertQueryRefused(t, route, "/api/v2/widgets?session=a&session=b", apicode.InvalidQuery, "session")
	assertQueryRefused(t, route, "/api/v2/widgets?sort=priority&sort=updated_at", apicode.InvalidQuery, "sort")
	if query, err := decodeQuery(t, route, "/api/v2/widgets?project=A&project=B"); err != nil || !slices.Equal(query.Project, []string{"A", "B"}) {
		t.Fatalf("a repeated slice key decoded %v, %v; want both values", query.Project, err)
	}
}

func TestTheV2DecoderRefusesABadBoolean(t *testing.T) {
	t.Parallel()
	route := widgetListRoute(routing.ListBounds{})
	for _, value := range []string{"1", "TRUE", "yes", ""} {
		assertQueryRefused(t, route, "/api/v2/widgets?pinned="+value, apicode.InvalidQuery, "pinned", "true or false")
	}
	if query, err := decodeQuery(t, route, "/api/v2/widgets?pinned=false"); err != nil || query.Pinned {
		t.Fatalf("pinned=false decoded %v, %v", query.Pinned, err)
	}
}

func TestTheV2DecoderReadsNoneAsTheUnsetValue(t *testing.T) {
	t.Parallel()
	route := widgetListRoute(routing.ListBounds{})
	for target, want := range map[string]routing.QueryFilter[string]{
		"/api/v2/widgets":              {},
		"/api/v2/widgets?issue=none":   {Set: true, None: true},
		"/api/v2/widgets?issue=ACME-1": {Set: true, Value: "ACME-1"},
	} {
		query, err := decodeQuery(t, route, target)
		if err != nil || query.Issue != want {
			t.Errorf("%s: issue = %+v, %v; want %+v", target, query.Issue, err, want)
		}
	}
}

func TestTheV2DecoderRefusesABadSort(t *testing.T) {
	t.Parallel()
	route := widgetListRoute(routing.ListBounds{})
	for _, value := range []string{"title", "--priority", "+priority", "priority,updated_at", ""} {
		assertQueryRefused(t, route, "/api/v2/widgets?sort="+value, apicode.InvalidQuery, "sort", "priority", "updated_at")
	}
	if query, err := decodeQuery(t, route, "/api/v2/widgets?sort=-priority"); err != nil || query.Sort != (routing.QuerySort{Field: "priority", Descending: true}) {
		t.Fatalf("sort=-priority decoded %+v, %v", query.Sort, err)
	}
}

func TestTheV2DecoderRefusesAnUnknownIncludeMember(t *testing.T) {
	t.Parallel()
	route := widgetListRoute(routing.ListBounds{})
	for _, value := range []string{"thread,bogus", "bogus", "thread,", ""} {
		assertQueryRefused(t, route, "/api/v2/widgets?include="+value, apicode.InvalidQuery, "include", "thread", "mark")
	}
	query, err := decodeQuery(t, route, "/api/v2/widgets?include=mark&include=thread")
	if err != nil || !slices.Equal(query.Include, []string{"mark", "thread"}) {
		t.Fatalf("include given twice decoded %v, %v", query.Include, err)
	}
}

func TestTheV2DecoderRefusesABadTime(t *testing.T) {
	t.Parallel()
	route := widgetListRoute(routing.ListBounds{})
	for _, value := range []string{"2026-11-17", "1763370000", "yesterday", "2026-11-17T09:00:00"} {
		assertQueryRefused(t, route, "/api/v2/widgets?from="+value, apicode.InvalidQuery, "from", "RFC3339")
	}
	for _, edge := range []time.Time{time.Date(0, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC)} {
		query, err := decodeQuery(t, route, "/api/v2/widgets?from="+edge.Format(time.RFC3339))
		if err != nil || query.From == nil || !query.From.Equal(edge) {
			t.Errorf("from=%s decoded to %v (%v), want that time", edge.Format(time.RFC3339), query.From, err)
		}
	}
}

func timeKeysOf(query reflect.Type) []string {
	var keys []string
	for index := range query.NumField() {
		field := query.Field(index)
		name, _, _ := strings.Cut(field.Tag.Get("query"), ",")
		switch {
		case field.Anonymous:
			keys = append(keys, timeKeysOf(field.Type)...)
		case field.Type == reflect.TypeFor[time.Time](), field.Type == reflect.TypeFor[*time.Time]():
			keys = append(keys, name)
		}
	}
	return keys
}

// encoding/json writes no time whose year in UTC is outside 0 to 9999, so an answer that gives the
// time of its request back would have no body.
func TestEachListRefusesATimeThatNoJSONAnswerHolds(t *testing.T) {
	t.Parallel()
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Register: apptest.RegisterModules})
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	hoursAgo := func(hours int) string {
		return time.Now().UTC().Add(-time.Duration(hours) * time.Hour).Format(time.RFC3339)
	}
	lists := 0
	for _, route := range requestkit.ServedAtForTest(core.ApiV2ForTest, testserver.ServedRoutes(served)) {
		if route.Method != http.MethodGet || !route.Decoded() || route.Query == nil {
			continue
		}
		keys := timeKeysOf(reflect.TypeOf(route.Query))
		if len(keys) == 0 {
			continue
		}
		lists++
		target := strings.NewReplacer("/issues/{key}", "/issues/"+issue.Key, "/projects/{key}", "/projects/CORE", "{session_id}", "s-1").Replace(route.Pattern)
		read := func(key, at string) *httptest.ResponseRecorder {
			query := url.Values{}
			for index, each := range keys {
				query.Set(each, hoursAgo(len(keys)-index))
			}
			query.Set(key, at)
			return apitest.DispatchRequest(t, handler, http.MethodGet, target+"?"+query.Encode(), nil, "alice")
		}
		for _, key := range keys {
			t.Run(route.Pattern+" "+key, func(t *testing.T) {
				for _, at := range []string{"9999-12-31T23:59:59-01:00", "0000-01-01T00:00:00+01:00"} {
					response := read(key, at)
					code, said := testserver.RefusalOf(t, response)
					if response.Code != http.StatusBadRequest || code != apicode.InvalidQuery.Name() || !strings.HasPrefix(said, key+" ") || !strings.Contains(said, "9999") {
						t.Errorf("%s=%s answered %d %q, want 400 INVALID_QUERY that names %s and the years", key, at, response.Code, response.Body, key)
					}
				}
			})
		}
	}
	if lists == 0 {
		t.Fatal("no list of /api/v2 takes a time")
	}
}

func TestTheV2DecoderKeepsExactTimePrecision(t *testing.T) {
	t.Parallel()
	type query struct {
		From *time.Time `query:"from" exact_time:"true"`
	}
	row := testserver.MadeUpRow()
	row.Query = query{}
	route := testserver.MadeUpV2Route(row)
	readQuery := api.WithAPIVersionForTest(core.ApiV2ForTest, func(w http.ResponseWriter, r *http.Request) {
		_, err := api.DecodeV2RequestForTest(r, route)
		if err != nil {
			api.ServerWriteV2DecodeErrorForTest(&api.ServerForTest{Server: &core.Server{}}, w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	for _, test := range []struct {
		name  string
		value string
	}{
		{name: "dot precision loss", value: "2026-11-17T09:00:00.0000000001Z"},
		{name: "precision loss at the eleventh digit", value: "2026-11-17T09:00:00.00000000101Z"},
		{name: "comma precision loss", value: "2026-11-17T09:00:00,0000000001Z"},
		{name: "comma fraction", value: "2026-11-17T09:00:00,0000000010Z"},
		{name: "offset hour out of range", value: "2026-11-17T09:00:00+24:00"},
		{name: "offset minute out of range", value: "2026-11-17T09:00:00+00:60"},
		{name: "one-digit hour", value: "2026-11-17T9:00:00Z"},
		{name: "invalid calendar with a leap second", value: "2026-02-30T23:59:60Z"},
		{name: "invalid clock with a leap second", value: "2026-02-28T24:00:60Z"},
		{name: "invalid offset with a leap second", value: "2026-02-28T23:59:60+00:60"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			response := httptest.NewRecorder()
			readQuery(response, httptest.NewRequest(http.MethodGet, "/api/v2/widgets?from="+url.QueryEscape(test.value), nil))
			if response.Code != http.StatusBadRequest {
				t.Fatalf("from=%s answered %d %s, want 400", test.value, response.Code, response.Body.String())
			}
			refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, response)
			if refusal.Code != "INVALID_QUERY" || !strings.HasPrefix(refusal.Error, "from must be an RFC3339 time") {
				t.Errorf("from=%s answered %s, want INVALID_QUERY naming the field and the required timestamp format", test.value, response.Body.String())
			}
		})
	}
	for _, test := range []struct {
		name  string
		value string
		want  time.Time
	}{
		{name: "one nanosecond", value: "2026-11-17T09:00:00.000000001Z", want: time.Date(2026, 11, 17, 9, 0, 0, 1, time.UTC)},
		{name: "lossless trailing zero", value: "2026-11-17T09:00:00.0000000010Z", want: time.Date(2026, 11, 17, 9, 0, 0, 1, time.UTC)},
		{name: "lowercase separator and zone with a nanosecond",
			value: "2026-11-17t09:00:00.0000000010z", want: time.Date(2026, 11, 17, 9, 0, 0, 1, time.UTC)},
		{name: "lowercase separator with a numeric offset",
			value: "2026-11-17t09:00:00+01:30", want: time.Date(2026, 11, 17, 7, 30, 0, 0, time.UTC)},
		{name: "lowercase zone alone",
			value: "2026-11-17T09:00:00z", want: time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC)},
		{name: "positive offset at the upper bound", value: "2026-11-17T09:00:00+23:59", want: time.Date(2026, 11, 16, 9, 1, 0, 0, time.UTC)},
		{name: "negative offset with lossless trailing zeroes", value: "2026-11-17T23:00:00.123456789000-02:30", want: time.Date(2026, 11, 18, 1, 30, 0, 123456789, time.UTC)},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			request, err := api.DecodeV2RequestForTest(httptest.NewRequest(http.MethodGet, "/api/v2/widgets?from="+url.QueryEscape(test.value), nil), route)
			if err != nil {
				t.Fatalf("from=%s refused: %v", test.value, err)
			}
			got := core.V2QueryForTest[query](request)
			if err != nil || got.From == nil || *got.From != test.want {
				t.Errorf("from=%s decoded to %v with %v, want %v", test.value, got.From, err, test.want)
			}
		})
	}
	for _, value := range []string{
		"2016-12-31T23:59:60Z",
		"2016-12-31t23:59:60.1z",
		"2026-02-28T23:59:60.1234567890Z",
		"2026-02-28T23:59:60.1234567891Z",
	} {
		response := httptest.NewRecorder()
		readQuery(response, httptest.NewRequest(http.MethodGet, "/api/v2/widgets?from="+url.QueryEscape(value), nil))
		refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, response)
		if response.Code != http.StatusBadRequest || refusal.Code != "INVALID_QUERY" ||
			refusal.Error != "leap seconds are not supported" {
			t.Errorf("from=%s answered %d %s, want 400 INVALID_QUERY for an unsupported leap second",
				value, response.Code, response.Body.String())
		}
	}
	t.Run("ordinary query keeps its existing grammar", func(t *testing.T) {
		route := widgetListRoute(core.ListBoundsForTest{})
		got, err := decodeQuery(t, route, "/api/v2/widgets?from=2026-11-17T09:00:00,0000000001Z")
		want := time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC)
		if err != nil || got.From == nil || *got.From != want {
			t.Errorf("ordinary query decoded to %v with %v, want %v", got.From, err, want)
		}
	})
}

func TestTheV2DecoderRefusesALimitAboveTheMaximum(t *testing.T) {
	t.Parallel()
	bounded := widgetListRoute(routing.ListBounds{Default: 20, Max: 100})
	assertQueryRefused(t, bounded, "/api/v2/widgets?limit=101", apicode.InvalidLimit, "100")
	for _, value := range []string{"0", "-1", "ten", "1.5", ""} {
		assertQueryRefused(t, bounded, "/api/v2/widgets?limit="+value, apicode.InvalidLimit, "100")
	}
	assertQueryRefused(t, bounded, "/api/v2/widgets?limit=5&limit=6", apicode.InvalidLimit, "100")
	if query, err := decodeQuery(t, bounded, "/api/v2/widgets?limit=100"); err != nil || query.Limit != 100 {
		t.Fatalf("limit=100 decoded %d, %v", query.Limit, err)
	}

	unbounded := widgetListRoute(routing.ListBounds{})
	assertQueryRefused(t, unbounded, "/api/v2/widgets?limit=201", apicode.InvalidLimit, "200")
	if query, err := decodeQuery(t, unbounded, "/api/v2/widgets"); err != nil || query.Limit != routing.DefaultListLimit {
		t.Fatalf("a row with no bounds answered limit %d, %v; want %d", query.Limit, err, routing.DefaultListLimit)
	}

	counting := widgetListRoute(routing.ListBounds{Default: 20, Max: 100, Counts: true})
	for _, value := range []string{"-1", "101", "ten"} {
		assertQueryRefused(t, counting, "/api/v2/widgets?limit="+value, apicode.InvalidLimit, "from 0 to 100")
	}
	for target, want := range map[string]int{"/api/v2/widgets": 20, "/api/v2/widgets?limit=0": 0, "/api/v2/widgets?limit=100": 100} {
		if query, err := decodeQuery(t, counting, target); err != nil || query.Limit != want {
			t.Errorf("%s on a list whose bounds count decoded limit %d, %v; want %d", target, query.Limit, err, want)
		}
	}

	whole := widgetListRoute(routing.ListBounds{Whole: true})
	assertQueryRefused(t, whole, "/api/v2/widgets?limit=0", apicode.InvalidLimit, "1 or more")
	for target, want := range map[string]int{"/api/v2/widgets": 0, "/api/v2/widgets?limit=100000": 100000} {
		if query, err := decodeQuery(t, whole, target); err != nil || query.Limit != want {
			t.Errorf("%s on a catalogue read whole decoded limit %d, %v; want %d", target, query.Limit, err, want)
		}
	}
}

func TestTheV2DecoderRefusesANegativeOffset(t *testing.T) {
	t.Parallel()
	route := widgetListRoute(routing.ListBounds{})
	for _, value := range []string{"-1", "first", ""} {
		assertQueryRefused(t, route, "/api/v2/widgets?offset="+value, apicode.InvalidOffset, "offset", "0 or more")
	}
	if query, err := decodeQuery(t, route, "/api/v2/widgets?offset=0"); err != nil || query.Offset != 0 {
		t.Fatalf("offset=0 decoded %d, %v", query.Offset, err)
	}
}

func madeUpStateRoute() core.ApiRouteForTest {
	row := testserver.MadeUpRow()
	row.Method, row.Pattern, row.Kind = http.MethodPut, "/widgets/{id}/state", routing.KindState
	row.Body = routing.RequestBody{Kind: routing.BodyStateUnion, Arms: map[string]reflect.Type{"resolved": reflect.TypeFor[apitest.WidgetResolved](), "answered": reflect.TypeFor[widgetAnswered]()}}
	row.Scope = routing.ScopeDeployment
	return testserver.MadeUpV2Route(row)
}

func TestTheV2DecoderRefusesAStateUnionWithAnUnknownState(t *testing.T) {
	t.Parallel()
	route := madeUpStateRoute()
	for _, body := range []string{`{"state":"bogus"}`, `{"text":"no state"}`, `{"state":7}`} {
		_, err := api.DecodeV2RequestForTest(apitest.RawJSONRequest(http.MethodPut, "/api/v2/widgets/w1/state", body), route)
		if refusalCodeOf(err) != "STATE_INVALID" || !strings.Contains(err.Error(), "answered, resolved") {
			t.Errorf("%s: decoded with %v, want STATE_INVALID naming answered, resolved", body, err)
		}
	}
	request, err := api.DecodeV2RequestForTest(apitest.RawJSONRequest(http.MethodPut, "/api/v2/widgets/w1/state", `{"state":"answered","text":"Yes."}`), route)
	if err != nil {
		t.Fatalf("decode an answered body: %v", err)
	}
	if arm, ok := core.V2BodyArmForTest(request).(widgetAnswered); !ok || arm.Text != "Yes." {
		t.Fatalf("the answered body decoded as %#v, want its own arm", core.V2BodyArmForTest(request))
	}
}

func TestTheV2DecoderIgnoresAnUndeclaredUploadField(t *testing.T) {
	t.Parallel()
	row := testserver.MadeUpRow()
	row.Method, row.Pattern = http.MethodPost, "/widgets/{id}/files"
	row.Body = routing.RequestBody{Kind: routing.BodyUpload, Type: widgetUpload{}}
	row.Scope = routing.ScopeDeployment
	route := testserver.MadeUpV2Route(row)
	body, contentType, err := apitest.MultipartUpload(map[string]string{
		"name": "notes.txt", "summary": "Two lines", "zz_undeclared": "ignored",
	}, "notes.txt", "text/plain", []byte("first\nsecond\n"))
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v2/widgets/w1/files", body)
	request.Header.Set("Content-Type", contentType)
	decoded, err := api.DecodeV2RequestForTest(request, route)
	if err != nil {
		t.Fatalf("an upload with an undeclared field was refused: %v", err)
	}
	fields := core.V2BodyForTest[widgetUpload](decoded)
	if fields.Name != "notes.txt" || fields.Summary == nil || *fields.Summary != "Two lines" {
		t.Fatalf("the upload's fields decoded as %+v", fields)
	}
	file := documents.V2UploadForTest(decoded)
	if file == nil || file.Name != "notes.txt" || file.ContentType != "text/plain" || string(file.Content) != "first\nsecond\n" {
		t.Fatalf("the upload's file decoded as %+v", file)
	}
}

func TestTheV2DecoderIgnoresAnUndeclaredBodyMember(t *testing.T) {
	t.Parallel()
	row := testserver.MadeUpRow()
	row.Method, row.Pattern = http.MethodPost, "/widgets"
	row.Body = routing.RequestBody{Kind: routing.BodyJSON, Type: apitest.WidgetBody{}}
	row.Scope = routing.ScopeDeployment
	route := testserver.MadeUpV2Route(row)
	const sent = `{"title":"A widget","zz_undeclared":{"deep":[1,2]}}`
	request, err := api.DecodeV2RequestForTest(apitest.RawJSONRequest(http.MethodPost, "/api/v2/widgets", sent), route)
	if err != nil {
		t.Fatalf("a body with an undeclared member was refused: %v", err)
	}
	if body := core.V2BodyForTest[apitest.WidgetBody](request); body.Title != "A widget" || body.Owner != nil {
		t.Fatalf("the body decoded as %+v", body)
	}
	again, err := io.ReadAll(request.Body)
	if err != nil || !bytes.Equal(again, []byte(sent)) {
		t.Fatalf("the body read again is %q, %v; want the bytes sent", again, err)
	}
	var members map[string]json.RawMessage
	decoded, held := core.DecodedV2ForTest(request)
	if !held || json.Unmarshal([]byte(sent), &members) != nil || len(core.V2RequestMembersForTest(decoded)) != len(members) {
		t.Fatalf("the decoder kept members %v (a decoded request on it: %v), want every member sent", core.V2RequestMembersForTest(decoded), held)
	}
}

func TestARowTheV2DecoderCannotReadRefusesToMount(t *testing.T) {
	t.Parallel()
	if faults := usecases.UndecodableRoutesForTest(slices.Concat(requestkit.MountRowForTest(testserver.MadeUpRow()), []core.ApiRouteForTest{widgetListRoute(routing.ListBounds{}), madeUpStateRoute()})); len(faults) > 0 {
		t.Fatalf("well-formed rows were refused: %q", faults)
	}
	type untagged struct {
		Project string
	}
	type sortWithoutDefault struct {
		Sort routing.QuerySort `query:"sort" enum:"priority"`
	}
	type enumOnABoolean struct {
		Pinned bool `query:"pinned" enum:"true"`
	}
	type limitWithItsOwnBound struct {
		Limit int `query:"limit" max:"10"`
	}
	type sessionOfItsOwn struct {
		Session string `query:"session"`
	}
	type commaScalar struct {
		Include string `query:"include,comma"`
	}
	type badDefault struct {
		Days int `query:"days" default:"week"`
	}
	type unreadType struct {
		Ratio float64 `query:"ratio"`
	}
	type unknownClosedSet struct {
		State string `query:"state" closedset:"ask_states"`
	}
	type closedSetWithAnEnum struct {
		State string `query:"state" enum:"open" closedset:"ask_state"`
	}
	person := routing.Scopes{"person"}
	for name, broken := range map[string]struct {
		change func(*core.RouteRowForTest)
		names  string
	}{
		"an untagged field":                {func(row *core.RouteRowForTest) { row.Query = untagged{} }, "carries no query tag"},
		"a sort with no default":           {func(row *core.RouteRowForTest) { row.Query = sortWithoutDefault{} }, "a sort names the order a query that names none is answered in"},
		"an enum on a boolean":             {func(row *core.RouteRowForTest) { row.Query = enumOnABoolean{} }, "an enum holds a string"},
		"a limit with a bound of its own":  {func(row *core.RouteRowForTest) { row.Query = limitWithItsOwnBound{} }, "the row's List bounds hold it"},
		"a session of its own":             {func(row *core.RouteRowForTest) { row.Query = sessionOfItsOwn{} }, "session is declared once for every /api/v2 route"},
		"a comma list that is no slice":    {func(row *core.RouteRowForTest) { row.Query = commaScalar{} }, "only a slice is a comma list"},
		"a default no value of its own":    {func(row *core.RouteRowForTest) { row.Query = badDefault{} }, `its default "week"`},
		"a type the decoder does not read": {func(row *core.RouteRowForTest) { row.Query = unreadType{} }, "the decoder reads string, bool, int, int64 and time.Time"},
		"a set that is not declared":       {func(row *core.RouteRowForTest) { row.Query = unknownClosedSet{} }, `its closedset tag names "ask_states"`},
		"a closed set beside an enum":      {func(row *core.RouteRowForTest) { row.Query = closedSetWithAnEnum{} }, "and this one has both"},
		"a query that is a pointer":        {func(row *core.RouteRowForTest) { row.Query = &widgetQuery{} }, "is no struct"},
		"bounds with no default":           {func(row *core.RouteRowForTest) { row.Query, row.List = widgetQuery{}, routing.ListBounds{Max: 10} }, "its List bounds"},
		"a union with no arms":             {func(row *core.RouteRowForTest) { row.Body = routing.RequestBody{Kind: routing.BodyStateUnion} }, "a union names its arms"},
		"a body that is a pointer": {func(row *core.RouteRowForTest) {
			row.Body = routing.RequestBody{Kind: routing.BodyJSON, Type: &apitest.WidgetBody{}}
		}, "never nil and never a pointer"},
		"a rule on an undeclared key": {func(row *core.RouteRowForTest) {
			row.Query = widgetQuery{}
			row.Authorities = []routing.AuthorityRule{{Where: routing.AuthorityWhere{In: routing.PartQuery, Name: "waiting_on"}, Value: "me", Scopes: person}}
		}, "reads a query key the route's Query does not declare"},
		"a rule on a value the enum does not list": {func(row *core.RouteRowForTest) {
			row.Query = widgetQuery{}
			row.Authorities = []routing.AuthorityRule{{Where: routing.AuthorityWhere{In: routing.PartQuery, Name: "state"}, Value: "opne", Scopes: person}}
		}, "names a value the key's enum does not list"},
		"a rule on a member no type declares": {func(row *core.RouteRowForTest) {
			row.Body = routing.RequestBody{Kind: routing.BodyJSON, Type: apitest.WidgetBody{}}
			row.Authorities = []routing.AuthorityRule{{Where: routing.AuthorityWhere{In: routing.PartBody, Name: "colour"}, Scopes: person}}
		}, "reads a body member no type of the route's Body declares"},
		"a rule on a state no arm is": {func(row *core.RouteRowForTest) {
			row.Body = routing.RequestBody{Kind: routing.BodyStateUnion, Arms: map[string]reflect.Type{"resolved": reflect.TypeFor[apitest.WidgetResolved]()}}
			row.Authorities = []routing.AuthorityRule{{Where: routing.AuthorityWhere{In: routing.PartBody, Name: "state"}, Value: "accepted", Scopes: person}}
		}, "names a state no arm of the union is"},
		"a rule with no scope": {func(row *core.RouteRowForTest) {
			row.Body = routing.RequestBody{Kind: routing.BodyJSON, Type: apitest.WidgetBody{}}
			row.Authorities = []routing.AuthorityRule{{Where: routing.AuthorityWhere{In: routing.PartBody, Name: "owner"}}}
		}, "names no member or key, or not one of a scope and Anyone"},
	} {
		row := testserver.MadeUpRow()
		broken.change(&row)
		if faults := usecases.UndecodableRoutesForTest([]core.ApiRouteForTest{testserver.MadeUpV2Route(row)}); len(faults) != 1 || !strings.Contains(faults[0], broken.names) {
			t.Errorf("%s: refused %q, want the row refused once, naming %q", name, faults, broken.names)
		}
	}

	infra979 := testserver.MadeUpRow()
	infra979.Undecoded = true
	infra979.Body = routing.RequestBody{Kind: routing.BodyJSON, Type: apitest.WidgetBody{}}
	infra979.Authorities = []routing.AuthorityRule{{Where: routing.AuthorityWhere{In: routing.PartBody, Name: "owner"}, Scopes: person}}
	faults := usecases.UndecodableRoutesForTest(requestkit.MountRowForTest(infra979))
	if len(faults) != 2 || !strings.HasPrefix(faults[0], "GET /api/v1/widgets: declares Authorities") ||
		!strings.HasPrefix(faults[1], "GET /api/v2/widgets: declares Authorities") {
		t.Fatalf("a row of the INFRA-979 tree that declares authorities was answered %q, want both of its mounts refused", faults)
	}
}

type widgetEcho struct {
	State   string   `json:"state"`
	Days    int      `json:"days"`
	Include []string `json:"include"`
	Title   string   `json:"title"`
	Owner   *string  `json:"owner"`
}

func TestABothVersionRowIsDecodedAndGatedAtBothPaths(t *testing.T) {
	t.Parallel()
	_, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	row := testserver.MadeUpRow()
	row.Method, row.Pattern, row.Kind = http.MethodPatch, "/widgets/{id}", routing.KindItem
	row.Scope = routing.ScopeDeployment
	row.Query = widgetQuery{}
	row.Body = routing.RequestBody{Kind: routing.BodyJSON, Type: apitest.WidgetBody{}}
	row.Authorities = append(routing.AnyoneChanges("title"), routing.AuthorityRule{Where: routing.AuthorityWhere{In: routing.PartBody, Name: "owner"}, Scopes: routing.Scopes{model.ScopePerson}})
	var runs atomic.Int32
	row.Handler = func(w http.ResponseWriter, r *http.Request) {
		runs.Add(1)
		if decoded, read := core.DecodedV2ForTest(r); !read || !core.V2RequestBodyReadForTest(decoded) {
			routing.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "the decoder read no query or no body of " + r.Pattern})
			return
		}
		query, body := core.V2QueryForTest[widgetQuery](r), core.V2BodyForTest[apitest.WidgetBody](r)
		routing.WriteJSON(w, http.StatusOK, widgetEcho{State: query.State, Days: query.Days, Include: query.Include, Title: body.Title, Owner: body.Owner})
	}

	mounts := requestkit.MountRowForTest(row)
	if faults := usecases.UndecodableRoutesForTest(mounts); len(faults) > 0 {
		t.Fatalf("the row served in both versions was refused: %q", faults)
	}
	mux := http.NewServeMux()
	var paths []string
	for _, route := range mounts {
		mux.HandleFunc(route.Method+" "+route.Pattern, api.ServerRouteHandlerForTest(served, route))
		paths = append(paths, strings.Replace(route.Pattern, "{id}", "w1", 1))
	}
	if want := []string{"/api/v1/widgets/w1", "/api/v2/widgets/w1"}; !slices.Equal(paths, want) {
		t.Fatalf("the row is mounted at %q, want %q", paths, want)
	}
	scopeless := testserver.PersonalTokenOwnedBy(t, database, "alice")
	personOnly := testserver.PersonalTokenOwnedBy(t, database, "alice", model.ScopePerson)

	var answers []string
	for _, path := range paths {
		admitted := apitest.TokenRequest(t, mux, http.MethodPatch, path+"?days=3&include=thread", map[string]any{"title": "Renamed"}, scopeless, "")
		echo := apitest.DecodeBody[widgetEcho](t, admitted)
		if admitted.Code != http.StatusOK || echo.State != "open" || echo.Days != 3 || !slices.Equal(echo.Include, []string{"thread"}) ||
			echo.Title != "Renamed" || echo.Owner != nil {
			t.Errorf("%s: a request the row admits was answered %d %s, want 200 the query and the body as the decoder read them",
				path, admitted.Code, admitted.Body.String())
		}
		answers = append(answers, admitted.Body.String())

		withScope := apitest.TokenRequest(t, mux, http.MethodPatch, path, map[string]any{"owner": "bob"}, personOnly, "")
		if owner := apitest.DecodeBody[widgetEcho](t, withScope).Owner; withScope.Code != http.StatusOK || owner == nil || *owner != "bob" {
			t.Errorf("%s: a member that needs person, with it, was answered %d %s, want 200 naming the owner", path, withScope.Code, withScope.Body.String())
		}

		before := runs.Load()
		unknown := apitest.TokenRequest(t, mux, http.MethodPatch, path+"?zz_undeclared=1", map[string]any{"title": "Renamed"}, scopeless, "")
		refusal := apitest.DecodeBody[routing.QueryKeyUnknownBody](t, unknown)
		if unknown.Code != http.StatusBadRequest || refusal.Code != "QUERY_KEY_UNKNOWN" || refusal.Key != "zz_undeclared" ||
			!slices.Equal(refusal.Declared, widgetQueryDeclares) {
			t.Errorf("%s: a query key the row does not declare was answered %d %s, want 400 QUERY_KEY_UNKNOWN naming it and %v",
				path, unknown.Code, unknown.Body.String(), widgetQueryDeclares)
		}
		testserver.AssertGateRefused(t, path+": a member that needs person",
			apitest.TokenRequest(t, mux, http.MethodPatch, path, map[string]any{"title": "Renamed", "owner": "bob"}, scopeless, ""),
			model.ScopePerson, "the member owner")
		if ran := runs.Load() - before; ran != 0 {
			t.Errorf("%s: the handler ran %d times behind the two refusals, want none", path, ran)
		}
	}
	if answers[0] != answers[1] {
		t.Errorf("one request was answered %s at /api/v1 and %s at /api/v2, want one answer", answers[0], answers[1])
	}
}

type renderedWidgetQuery struct {
	core.PageQueryForTest
	Include []string `query:"include,comma" enum:"thread,mark" renders:"mark"`
}

func TestTheRendersTagHoldsTheListsPage(t *testing.T) {
	t.Parallel()
	type rendersOnAString struct {
		core.PageQueryForTest
		Include string `query:"include" enum:"text" renders:"text"`
	}
	type rendersOutsideItsEnum struct {
		core.PageQueryForTest
		Include []string `query:"include,comma" enum:"text" renders:"text,blocks"`
	}
	type rendersWithNoLimit struct {
		Include []string `query:"include,comma" enum:"text" renders:"text"`
	}
	type rendersTwice struct {
		core.PageQueryForTest
		Include []string `query:"include,comma" enum:"text" renders:"text"`
		Expand  []string `query:"expand,comma" enum:"body" renders:"body"`
	}
	well := testserver.MadeUpRow()
	well.Query = renderedWidgetQuery{}
	if faults := usecases.UndecodableRoutesForTest([]core.ApiRouteForTest{testserver.MadeUpV2Route(well)}); len(faults) > 0 {
		t.Fatalf("a list whose include renders one member was refused: %q", faults)
	}
	for name, broken := range map[string]struct {
		query any
		names string
	}{
		"a renders tag on a field that is no list": {rendersOnAString{}, "renders names the include members that render each listed row, and this field is no list"},
		"a member its enum does not hold":          {rendersOutsideItsEnum{}, `renders names "blocks", which its enum "text" does not hold`},
		"a query that takes no limit":              {rendersWithNoLimit{}, `declares renders on the query key "include" and takes no limit`},
		"a renders tag on two fields":              {rendersTwice{}, `declares renders on the query keys "expand" and "include"`},
	} {
		row := testserver.MadeUpRow()
		row.Query = broken.query
		if faults := usecases.UndecodableRoutesForTest([]core.ApiRouteForTest{testserver.MadeUpV2Route(row)}); len(faults) != 1 || !strings.Contains(faults[0], broken.names) {
			t.Errorf("%s: refused %q, want the row refused once, naming %q", name, faults, broken.names)
		}
	}

	decode := func(t *testing.T, bounds routing.ListBounds, target string) (renderedWidgetQuery, error) {
		t.Helper()
		row := testserver.MadeUpRow()
		row.Query, row.List = renderedWidgetQuery{}, bounds
		request, err := api.DecodeV2RequestForTest(httptest.NewRequest(http.MethodGet, target, nil), testserver.MadeUpV2Route(row))
		if err != nil {
			return renderedWidgetQuery{}, err
		}
		return core.V2QueryForTest[renderedWidgetQuery](request), nil
	}
	for _, target := range []string{"/api/v2/widgets?include=mark&limit=21", "/api/v2/widgets?include=thread,mark&limit=200"} {
		if _, err := decode(t, routing.ListBounds{}, target); refusalCodeOf(err) != apicode.InvalidLimit.Name() ||
			!strings.Contains(err.Error(), "limit must be one integer from 1 to 20 with include=mark, which renders each listed row") {
			t.Errorf("%s: decoded with %v, want 400 INVALID_LIMIT naming 1 to 20 and include=mark alone", target, err)
		}
	}
	for _, read := range []struct {
		bounds routing.ListBounds
		target string
		limit  int
	}{
		{routing.ListBounds{}, "/api/v2/widgets?include=mark", 20},
		{routing.ListBounds{}, "/api/v2/widgets?include=thread,mark", 20},
		{routing.ListBounds{}, "/api/v2/widgets?include=mark&limit=20", 20},
		{routing.ListBounds{}, "/api/v2/widgets?include=mark&limit=5", 5},
		{routing.ListBounds{}, "/api/v2/widgets?include=thread&limit=21", 21},
		{routing.ListBounds{}, "/api/v2/widgets?limit=21", 21},
		{routing.ListBounds{}, "/api/v2/widgets?include=thread", routing.DefaultListLimit},
		{routing.ListBounds{Default: 10, Max: 100}, "/api/v2/widgets?include=mark", 10},
	} {
		if query, err := decode(t, read.bounds, read.target); err != nil || query.Limit != read.limit {
			t.Errorf("%s on a list bounded %+v decoded limit %d, %v; want %d", read.target, read.bounds, query.Limit, err, read.limit)
		}
	}
}
