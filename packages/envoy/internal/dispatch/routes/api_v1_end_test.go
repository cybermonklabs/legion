package routes

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func apiV1EndRouter(t *testing.T, database *store.Store, end time.Time, now *time.Time) http.Handler {
	t.Helper()
	people := newMemoryPeople()
	ctx, err := BuildAppContext(withDocuments(t, AppContextOptions{
		SigningKey: testSigningKey,
		People:     people,
		Identity:   identity.HeaderIdentity{People: people},
		Store:      database,
		Lifetime:   t.Context(),
		TestHooks:  everyRouteHooks(),
		APIV1End:   end,
	}))
	if err != nil {
		t.Fatalf("build context: %v", err)
	}
	standInEventLog(ctx, 0)
	ctx.now = func() time.Time { return *now }
	handler, background := New(ctx, api.Register, roles.All)
	cleanupRouterBackground(t, background)
	return handler
}

var (
	testAPIV1End    = time.Date(2027, time.January, 1, 9, 0, 0, 0, time.FixedZone("", 9*60*60))
	testSunset      = "Fri, 01 Jan 2027 00:00:00 GMT"
	testEndedReason = "/api/v1 ended at 2027-01-01T09:00:00+09:00; GET /api/v2 lists every route"
)

type apiV1Request struct {
	what, method, path string
	status             int
	link               string
}

var apiV1Requests = []apiV1Request{
	{"a route", http.MethodGet, "/api/v1/schema/blocks", http.StatusOK, `</api/v2/block-schema>; rel="successor-version"`},
	{"an unknown path", http.MethodGet, "/api/v1/no-such-route", http.StatusNotFound, `</api/v2>; rel="successor-version"`},
}

type apiV1EndLoggedRequest struct{ method, path, route string }

var apiV1EndLoggedRequests = []apiV1EndLoggedRequest{
	{http.MethodGet, "/api/v1/schema/blocks", "/api/v1/schema/blocks"},
	{http.MethodGet, "/api/v1/no-such-route", unmatchedRoute},
}

func serveAt(handler http.Handler, method, path string) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(method, "http://dispatch.test"+path, nil))
	return response
}

func TestAV1AnswerCarriesItsDeprecationSuccessorAndSunset(t *testing.T) {
	t.Parallel()
	if !apiV1DeprecatedAt.Equal(apiV1DeprecatedAt.UTC().Truncate(24 * time.Hour)) {
		t.Fatalf("apiV1DeprecatedAt = %v, want 00:00Z of a day (decision 10)", apiV1DeprecatedAt)
	}
	deprecation := "@" + strconv.FormatInt(apiV1DeprecatedAt.Unix(), 10)
	now := testAPIV1End.Add(-24 * time.Hour)
	database := storetest.Open(t)
	for _, end := range []time.Time{testAPIV1End, {}} {
		var wantSunset []string
		if !end.IsZero() {
			wantSunset = []string{testSunset}
		}
		handler := apiV1EndRouter(t, database, end, &now)
		for _, request := range apiV1Requests {
			response := serveAt(handler, request.method, request.path)
			if response.Code != request.status || response.Header().Get("Deprecation") != deprecation ||
				!slices.Equal(response.Header().Values("Link"), []string{request.link}) || !slices.Equal(response.Header().Values("Sunset"), wantSunset) {
				t.Errorf("end %v, %s: %s %s answered %d with Deprecation %q, Link %q, Sunset %q; want %d with %q, %q and %q",
					end, request.what, request.method, request.path, response.Code, response.Header().Get("Deprecation"),
					response.Header().Values("Link"), response.Header().Values("Sunset"), request.status, deprecation, request.link, wantSunset)
			}
		}
		unknown := serveAt(handler, http.MethodGet, "/api/v1/no-such-route")
		if body := requireCodedRefusal(t, "an unknown /api/v1 path", unknown, http.StatusNotFound, "NOT_FOUND"); body.Error != "no route for GET /api/v1/no-such-route" || body.Hint != "GET /api/v1 lists every route" {
			t.Errorf("end %v: an unknown /api/v1 path answered %s, want /api/v1's no-route answer", end, unknown.Body.String())
		}
		for _, path := range []string{"/api/v2/block-schema", "/api/v2/no-such-route"} {
			v2 := serveAt(handler, http.MethodGet, path)
			requireNoAPIV1Headers(t, path, v2.Header())
		}
	}
}

func TestARouteAwaitingItsV2RouteCarriesDeprecationAndLinksV2(t *testing.T) {
	t.Parallel()
	deprecation := "@" + strconv.FormatInt(apiV1DeprecatedAt.Unix(), 10)
	now := testAPIV1End.Add(-24 * time.Hour)
	handler := apiV1EndRouter(t, nil, testAPIV1End, &now)
	for _, request := range []struct {
		method string
		status int
		code   string
	}{
		{http.MethodGet, http.StatusBadRequest, "INVALID_QUERY"},
		{http.MethodPost, http.StatusForbidden, "RESULTS_SCOPE_REQUIRED"},
	} {
		const path = "/api/v1/projects/CORE/results"
		sent := httptest.NewRequest(request.method, "http://dispatch.test"+path, nil)
		sent.Header.Set("X-Dispatch-User", "alice")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, sent)
		requireCodedRefusal(t, request.method+" "+path, response, request.status, request.code)
		if response.Header().Get("Deprecation") != deprecation ||
			!slices.Equal(response.Header().Values("Link"), []string{`</api/v2>; rel="successor-version"`}) ||
			!slices.Equal(response.Header().Values("Sunset"), []string{testSunset}) {
			t.Errorf("%s %s answered %d with Deprecation %q, Link %q, Sunset %q; want %q, the Link to /api/v2 and %q",
				request.method, path, response.Code, response.Header().Get("Deprecation"), response.Header().Values("Link"),
				response.Header().Values("Sunset"), deprecation, testSunset)
		}
	}
}

func TestAV1AnswerTheDrainReplacesCarriesItsDeprecationSuccessorAndSunset(t *testing.T) {
	t.Parallel()
	now := testAPIV1End.Add(-24 * time.Hour)
	handler := apiV1EndRouter(t, nil, testAPIV1End, &now)
	request := httptest.NewRequest(http.MethodPost, "http://dispatch.test/api/v1/issues/CORE-1/comments?q=%00", bytes.NewReader(make([]byte, 2<<20)))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", "alice")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	requireCodedRefusal(t, "a /api/v1 write past its body limit", response, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE")
	deprecation := "@" + strconv.FormatInt(apiV1DeprecatedAt.Unix(), 10)
	link := []string{`</api/v2/issues/CORE-1/comments>; rel="successor-version"`}
	if response.Header().Get("Deprecation") != deprecation || !slices.Equal(response.Header().Values("Link"), link) ||
		!slices.Equal(response.Header().Values("Sunset"), []string{testSunset}) {
		t.Errorf("the 413 carries Deprecation %q, Link %q, Sunset %q; want %q, %q and %q",
			response.Header().Get("Deprecation"), response.Header().Values("Link"), response.Header().Values("Sunset"), deprecation, link, testSunset)
	}
}

func TestAPIV1EndsAtTheInstantItsSettingNames(t *testing.T) {
	t.Parallel()
	now := testAPIV1End.Add(-time.Nanosecond)
	handler := apiV1EndRouter(t, storetest.Open(t), testAPIV1End, &now)
	if before := serveAt(handler, http.MethodGet, "/api/v1/schema/blocks"); before.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/schema/blocks just before the end answered %d %s, want 200", before.Code, before.Body.String())
	}
	for _, at := range []time.Time{testAPIV1End, testAPIV1End.Add(24 * time.Hour)} {
		now = at
		for _, request := range apiV1Requests {
			response := serveAt(handler, request.method, request.path)
			body := requireCodedRefusal(t, request.what+" at "+at.String(), response, http.StatusGone, "API_V1_ENDED")
			if body.Error != testEndedReason || body.Hint != "GET /api/v2" {
				t.Errorf("at %v, %s: %s %s answered %s, want error %q and hint GET /api/v2", at, request.what, request.method, request.path, response.Body.String(), testEndedReason)
			}
			if link := response.Header().Values("Link"); !slices.Equal(link, []string{`</api/v2>; rel="successor-version"`}) || response.Header().Get("Sunset") != "" {
				t.Errorf("at %v, %s: the 410 carries Link %q and Sunset %q, want the Link to /api/v2 and no Sunset", at, request.what, link, response.Header().Get("Sunset"))
			}
		}
		const encoded = "/api/v1/issues/..%2F..%2Fv2/comments"
		requireCodedRefusal(t, encoded+" at "+at.String(), serveAt(handler, http.MethodGet, encoded), http.StatusGone, "API_V1_ENDED")
		const outside = "/api%2Fv1/issues"
		unserved := serveAt(handler, http.MethodGet, outside)
		requireCodedRefusal(t, outside+" at "+at.String(), unserved, http.StatusNotFound, "NOT_FOUND")
		requireNoAPIV1Headers(t, outside, unserved.Header())
		v2 := serveAt(handler, http.MethodGet, "/api/v2/block-schema")
		if v2.Code != http.StatusOK {
			t.Errorf("at %v: GET /api/v2/block-schema answered %d, want 200", at, v2.Code)
		}
		requireNoAPIV1Headers(t, "/api/v2/block-schema", v2.Header())
	}
}

func TestAMemberAnswersAsItsV1ReadSentAloneOnEachSideOfTheEnd(t *testing.T) {
	t.Parallel()
	now := testAPIV1End.Add(-time.Nanosecond)
	handler := apiV1EndRouter(t, storetest.Open(t), testAPIV1End, &now)
	signedIn := func(path string) *httptest.ResponseRecorder {
		sent := httptest.NewRequest(http.MethodGet, "http://dispatch.test"+path, nil)
		sent.Header.Set("X-Dispatch-User", "alice")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, sent)
		return response
	}
	reads := []string{"/api/v1/asks/0b6f8d3e-5c1a-4f2e-9a7b-3d4c5e6f7a8b", "/api/v1/issues/NOPE-1/summary"}
	for _, at := range []time.Time{testAPIV1End.Add(-time.Nanosecond), testAPIV1End, testAPIV1End.Add(24 * time.Hour)} {
		now = at
		for _, read := range reads {
			alone := signedIn(read)
			if at.Before(testAPIV1End) {
				requireCodedRefusal(t, read+" sent alone just before the end", alone, http.StatusNotFound, "NOT_FOUND")
			} else {
				body := requireCodedRefusal(t, read+" sent alone at "+at.String(), alone, http.StatusGone, "API_V1_ENDED")
				if body.Error != testEndedReason || body.Hint != "GET /api/v2" {
					t.Errorf("at %v: %s sent alone answered %s, want error %q and hint GET /api/v2", at, read, alone.Body.String(), testEndedReason)
				}
			}
			several := signedIn("/api/v2/reference-reads?" + url.Values{"read": {read}}.Encode())
			var page struct {
				Items []struct {
					Status int             `json:"status"`
					Body   json.RawMessage `json:"body"`
				} `json:"items"`
			}
			if err := json.Unmarshal(several.Body.Bytes(), &page); several.Code != http.StatusOK || err != nil || len(page.Items) != 1 {
				t.Fatalf("at %v: GET /api/v2/reference-reads naming %s answered %d %s, want 200 and a page of one member", at, read, several.Code, several.Body.String())
			}
			if member := page.Items[0]; member.Status != alone.Code || !sameJSON(member.Body, alone.Body.Bytes()) {
				t.Errorf("at %v: the member %s answered %d %s; the read sent alone answered %d %s", at, read, member.Status, member.Body, alone.Code, alone.Body.String())
			}
		}
	}
}

func sameJSON(a, b []byte) bool {
	var left, right any
	return json.Unmarshal(a, &left) == nil && json.Unmarshal(b, &right) == nil && reflect.DeepEqual(left, right)
}

func requireNoAPIV1Headers(t *testing.T, path string, headers http.Header) {
	t.Helper()
	for _, name := range []string{"Deprecation", "Sunset"} {
		if got := headers.Values(name); len(got) != 0 {
			t.Errorf("GET %s has %s %q, want none", path, name, got)
		}
	}
	for _, link := range headers.Values("Link") {
		if strings.Contains(link, `; rel="successor-version"`) {
			t.Errorf("GET %s has a successor-version Link %q, want none", path, link)
		}
	}
}

//nolint:paralleltest // captureAccessLog replaces the default logger and accesslog output.
func TestTheEndOfAPIV1WritesAnAccessLogLine(t *testing.T) {
	now := testAPIV1End.Add(24 * time.Hour)
	handler := apiV1EndRouter(t, nil, testAPIV1End, &now)
	for _, request := range apiV1EndLoggedRequests {
		logged := captureAccessLog(t)
		sent := httptest.NewRequest(request.method, "http://dispatch.test"+request.path, nil)
		sent.Header.Set("User-Agent", "legacy-client/1.0")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, sent)
		if response.Code != http.StatusGone {
			t.Fatalf("%s %s after the end answered %d %s, want 410", request.method, request.path, response.Code, response.Body.String())
		}
		lines := routeLines(logged, request.route)
		if len(lines) != 1 {
			t.Fatalf("%s %s after the end wrote %d access-log lines under route %s, want one; the log holds %q", request.method, request.path, len(lines), request.route, logged.String())
		}
		var line struct {
			Method    string `json:"method"`
			Path      string `json:"path"`
			Status    int    `json:"status"`
			UserAgent string `json:"user_agent"`
		}
		if err := json.Unmarshal([]byte(lines[0]), &line); err != nil {
			t.Fatalf("%s %s after the end: access-log line %q does not read as its members, the status a number: %v", request.method, request.path, lines[0], err)
		}
		if line.Method != request.method || line.Path != request.path || line.Status != http.StatusGone || line.UserAgent != "legacy-client/1.0" {
			t.Errorf("%s %s after the end: access-log line %q names method %q, path %q, status %d and user_agent %q, want %s, %s, 410 and legacy-client/1.0",
				request.method, request.path, lines[0], line.Method, line.Path, line.Status, line.UserAgent, request.method, request.path)
		}
	}
}
