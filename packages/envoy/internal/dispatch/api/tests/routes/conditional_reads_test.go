//go:build testhooks

package routes_test

import (
	"bytes"
	"cmp"
	"encoding/json"
	"mime"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/callerheadertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/files"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/files/filestest"
)

const openAPICacheControl = "max-age=300"

var routeCacheControls = map[string]string{
	"GET /api/v2/projects/{key}/controller":   "private, no-store",
	"GET /api/internal/openapi":               openAPICacheControl,
	"GET /api/v2/openapi":                     openAPICacheControl,
	"GET /api/v2/request-keys/{key}/received": "private, no-store",
}

var routesWithTheirOwnValidator = map[string]bool{
	"GET /api/v2/artifacts/{id}/comments":      true,
	"GET /api/v2/comments/{id}/body":           true,
	"GET /api/v2/issues/{key}/comments":        true,
	"GET /api/v2/issues/{key}/comment-threads": true,
	"GET /api/v2/issues/{key}/events":          true,
	"GET /api/v2/issues/{key}/references":      true,
	"GET /api/v2/me/inbox":                     true,
	"GET /api/v2/reference-targets":            true,
}

type conditionalRead func(gzip bool, ifNoneMatch string) *httptest.ResponseRecorder

func requireConditionalReads(t *testing.T, route core.ApiRouteForTest, read conditionalRead) bool {
	t.Helper()
	name := route.Method + " " + route.Pattern
	noETag := route.Shape.NoETag != ""
	plain := read(false, "")
	if plain.Code != http.StatusOK {
		t.Logf("%s NoETag=%t reads %d", name, noETag, plain.Code)
		t.Fatalf("%s: read 1 answered %d %s, want 200", name, plain.Code, plain.Body.String())
	}
	if mediaType, _, _ := mime.ParseMediaType(plain.Header().Get("Content-Type")); mediaType != "application/json" {
		t.Logf("%s NoETag=%t reads %d: not JSON (%s): not held", name, noETag, plain.Code, plain.Header().Get("Content-Type"))
		return false
	}
	gzipped := read(true, "")
	plainTag, gzipTag := plain.Header().Get("ETag"), gzipped.Header().Get("ETag")
	if noETag {
		plainTag, gzipTag = "*", "*"
	}
	revalidated := read(false, plainTag)
	gzipRevalidated := read(true, gzipTag)
	t.Logf("%s NoETag=%t reads %d %d %d (gzip conditional %d)", name, noETag, plain.Code, gzipped.Code, revalidated.Code, gzipRevalidated.Code)

	if noETag {
		for index, answer := range []*httptest.ResponseRecorder{plain, gzipped, revalidated, gzipRevalidated} {
			if tag := answer.Header().Get("ETag"); tag != "" {
				t.Errorf("%s names NoETag (%s), and read %d carries ETag %s, want none", name, route.Shape.NoETag, index+1, tag)
			}
		}
		if revalidated.Code != http.StatusOK || gzipRevalidated.Code != http.StatusOK {
			t.Errorf("%s names NoETag, and its reads naming If-None-Match: * answered %d and %d under gzip, want 200: no layer is there to match it",
				name, revalidated.Code, gzipRevalidated.Code)
		}
		return true
	}

	ownValidator := routesWithTheirOwnValidator[name]
	for index, answer := range []*httptest.ResponseRecorder{plain, gzipped} {
		wantCacheControl := cmp.Or(routeCacheControls[name], api.TaggedAnswerCacheControlForTest)
		if wantCacheControl == openAPICacheControl && answer.Header().Get(callerheadertest.Header) != "" {
			wantCacheControl = api.TaggedAnswerCacheControlForTest
		}
		tag := answer.Header().Get("ETag")
		if answer.Code != http.StatusOK {
			t.Errorf("%s: read %d answered %d %s, want 200", name, index+1, answer.Code, answer.Body.String())
		}
		if !apitest.StrongETag(tag) {
			t.Errorf("%s: read %d carries ETag %q, want a strong tag: quoted, with no W/", name, index+1, tag)
		}
		if !ownValidator && tag != apitest.BodyETag(answer.Body.Bytes()) {
			t.Errorf("%s: read %d carries ETag %s, want %s, the SHA-256 of the %d bytes it sent", name, index+1, tag,
				apitest.BodyETag(answer.Body.Bytes()), answer.Body.Len())
		}
		if got := answer.Header().Get("Cache-Control"); got != wantCacheControl {
			t.Errorf("%s: read %d carries Cache-Control %q, want %q", name, index+1, got, wantCacheControl)
		}
	}
	switch encoding := gzipped.Header().Get("Content-Encoding"); {
	case ownValidator:
		if gzipTag != plainTag {
			t.Errorf("%s makes its own validator, and read 2 under gzip carries %s where read 1 carries %s, want one tag for both codings",
				name, gzipTag, plainTag)
		}
	case encoding == "gzip":
		if gzipTag == plainTag {
			t.Errorf("%s: read 2 under gzip carries read 1's tag %s, want a tag of its own coding", name, plainTag)
		}
	case encoding == "":
		if gzipTag != plainTag {
			t.Errorf("%s: read 2 under gzip was not compressed, and carries %s where read 1 carries %s, want the same tag", name, gzipTag, plainTag)
		}
	default:
		t.Errorf("%s: read 2 under gzip carries Content-Encoding %q, want gzip or none", name, encoding)
	}

	if revalidated.Code != http.StatusNotModified {
		t.Errorf("%s: read 3, naming read 1's tag %s, answered %d, want 304%s", name, plainTag, revalidated.Code,
			apitest.WhereTheAnswerMoved(plain.Body.Bytes(), revalidated.Body.Bytes()))
	} else {
		if revalidated.Body.Len() != 0 {
			t.Errorf("%s: read 3's 304 carries %d bytes of body, want none", name, revalidated.Body.Len())
		}
		if got := revalidated.Header().Get("ETag"); got != plainTag {
			t.Errorf("%s: read 3's 304 carries ETag %s, want read 1's %s", name, got, plainTag)
		}
		if got, want := revalidated.Header().Get("Cache-Control"), plain.Header().Get("Cache-Control"); got != want {
			t.Errorf("%s: read 3's 304 carries Cache-Control %q, want read 1's %q", name, got, want)
		}
		if got, want := revalidated.Header().Values("Vary"), plain.Header().Values("Vary"); !slices.Equal(got, want) {
			t.Errorf("%s: read 3's 304 carries Vary %q, want read 1's %q", name, got, want)
		}
		for _, describesABody := range []string{"Content-Type", "Content-Encoding", "Content-Length"} {
			if got := revalidated.Header().Values(describesABody); len(got) > 0 {
				t.Errorf("%s: read 3's 304 carries %s %q, want none: it has no body", name, describesABody, got)
			}
		}
	}
	if gzipRevalidated.Code != http.StatusNotModified || gzipRevalidated.Header().Get("ETag") != gzipTag {
		t.Errorf("%s: read 4 under gzip, naming read 2's tag %s, answered %d with ETag %q, want 304 with that tag",
			name, gzipTag, gzipRevalidated.Code, gzipRevalidated.Header().Get("ETag"))
	}
	return true
}

// TestTheTwoINFRA979ReadsAnswerAnETagAndA304 reads the three /api/v2 GET rows marked OfINFRA979 that
// name no NoETag as the route tour's conditional-reads reads every route it walks: the tour leaves
// those rows out, and the other GET row marked OfINFRA979 names NoETag
// (TestTheLegionBoardReadCarriesNoETag).
func TestTheTwoINFRA979ReadsAnswerAnETagAndA304(t *testing.T) {
	t.Parallel()
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	apitest.SeedLegionProjects(t, handler, "CONDREAD")
	apitest.NameLegionDaemon(t, handler, "CONDREAD", "http://legion-condread.invalid:13370")
	routes := api.ServerRoutesForTest(served)
	for _, read := range []struct{ pattern, target string }{
		{"/api/v2/projects/{key}/legion/daemon", "/api/v2/projects/CONDREAD/legion/daemon"},
		{"/api/v2/projects/{key}/legion/observations", "/api/v2/projects/CONDREAD/legion/observations?from=2026-01-01T00:00:00Z&to=2027-01-01T00:00:00Z"},
		{"/api/v2/settings/delivery", "/api/v2/settings/delivery"},
	} {
		t.Run(read.pattern, func(t *testing.T) {
			index := slices.IndexFunc(routes, func(route core.ApiRouteForTest) bool {
				return route.Method == http.MethodGet && route.Pattern == read.pattern
			})
			if index < 0 {
				t.Fatalf("the server mounts no GET %s", read.pattern)
			}
			route := routes[index]
			held := requireConditionalReads(t, route, func(gzip bool, ifNoneMatch string) *httptest.ResponseRecorder {
				return testserver.ListRead(t, handler, read.target, apitest.ListReadOptions{Gzip: gzip, Etag: ifNoneMatch})
			})
			if !held {
				t.Fatalf("UNKNOWN: GET %s answered no JSON, so its reads prove nothing of the layer", read.target)
			}
		})
	}
}

// TestTheLegionBoardReadCarriesNoETag reads the /api/v2 GET row marked OfINFRA979 that names
// NoETag, which the route tour leaves out with the rest of those rows: the Legion board. Its answer
// holds computed_at, the moment its handler computed it, so it moves with the clock: no two reads
// send the same bytes, and a tag of them would answer no 304 and cost the layer its hold and its
// hash on every read. The test holds that two reads a while apart both answer 200 with no ETag, and
// that their computed_at differs, each the server clock's moment at its read.
func TestTheLegionBoardReadCarriesNoETag(t *testing.T) {
	t.Parallel()
	const readsApart = time.Second
	fake := clocktest.New(apitest.FakeClockEpoch)
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Clock: fake})
	apitest.SeedMeasuresSettings(t, database)
	apitest.SeedLegionProjects(t, handler, "NOETAG")
	apitest.NameLegionDaemon(t, handler, "NOETAG", "http://legion-noetag.invalid:13370")
	routes := api.ServerRoutesForTest(served)
	for _, read := range []struct {
		pattern, target string
		computedAt      []string
	}{
		{"/api/v2/projects/{key}/legion/board", "/api/v2/projects/NOETAG/legion/board", []string{"computed_at"}},
	} {
		t.Run(read.pattern, func(t *testing.T) {
			index := slices.IndexFunc(routes, func(route core.ApiRouteForTest) bool {
				return route.Method == http.MethodGet && route.Pattern == read.pattern
			})
			if index < 0 {
				t.Fatalf("the server mounts no GET %s", read.pattern)
			}
			route := routes[index]
			name := route.Method + " " + route.Pattern
			member := strings.Join(read.computedAt, ".")
			var at [2]time.Time
			at[0] = fake.Now()
			first := testserver.ListRead(t, handler, read.target, apitest.ListReadOptions{})
			fake.Advance(readsApart)
			at[1] = fake.Now()
			again := testserver.ListRead(t, handler, read.target, apitest.ListReadOptions{})
			var computedAt [2]string
			for index, answer := range []*httptest.ResponseRecorder{first, again} {
				if answer.Code != http.StatusOK {
					t.Fatalf("%s: read %d answered %d %s, want 200", name, index+1, answer.Code, answer.Body.String())
				}
				if tag := answer.Header().Get("ETag"); tag != "" {
					t.Errorf("%s: read %d carries ETag %s, want none: its %s moves with the clock, so no read answers 304 to it",
						name, index+1, tag, member)
				}
				var value any
				mediaType, _, _ := mime.ParseMediaType(answer.Header().Get("Content-Type"))
				if mediaType != "application/json" || json.Unmarshal(answer.Body.Bytes(), &value) != nil {
					t.Fatalf("UNKNOWN: %s: read %d answered no JSON (Content-Type %q), so it shows no %s: %s",
						name, index+1, answer.Header().Get("Content-Type"), member, answer.Body.String())
				}
				for _, key := range read.computedAt {
					object, _ := value.(map[string]any)
					value = object[key]
				}
				computedAt[index], _ = value.(string)
				if computedAt[index] == "" {
					t.Errorf("%s: read %d answers %s %v, want the time it was computed", name, index+1, member, value)
				} else if when, err := time.Parse(time.RFC3339Nano, computedAt[index]); err != nil || !when.Equal(at[index]) {
					t.Errorf("%s: read %d answers %s %s (%v), want %s, the server clock's moment at the read",
						name, index+1, member, computedAt[index], err, at[index].Format(time.RFC3339Nano))
				}
			}
			t.Logf("%s NoETag=%t reads %d %d %s apart, ETag %q %q, %s %s then %s", name, route.Shape.NoETag != "",
				first.Code, again.Code, readsApart, first.Header().Get("ETag"), again.Header().Get("ETag"), member, computedAt[0], computedAt[1])
			if computedAt[0] == computedAt[1] {
				t.Errorf("%s: two reads %s apart both answer %s %s, want two times: its NoETag reason is that it moves with the clock",
					name, readsApart, member, computedAt[0])
			}
		})
	}
}

// TestAWriteChangesTheTagOfTheReadThatShowsIt holds that a write changing the answer changes its
// tag: a comment raises the issue read's comment_count, so a reader holding the tag it had before
// is answered the whole new answer, not a 304 that would keep the old count on its page.
func TestAWriteChangesTheTagOfTheReadThatShowsIt(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	key := apitest.IssueWithComments(t, handler, "TAGMOVES", 1)
	testserver.AwaitSettledDocuments(t, database)
	target := "/api/v2/issues/" + key + "?include=comment_count"
	type commentCount struct {
		CommentCount int `json:"comment_count"`
	}

	first := testserver.ListRead(t, handler, target, apitest.ListReadOptions{})
	tag := apitest.ListETagOf(t, first, "GET "+target)
	before := apitest.DecodeBody[commentCount](t, first).CommentCount
	apitest.RequireNotModified(t, testserver.ListRead(t, handler, target, apitest.ListReadOptions{Etag: tag}), tag, "GET "+target+" holding its own tag, before the write")

	apitest.WriteAs(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{"body": "A comment the issue read counts."}, http.StatusCreated)
	after := testserver.ListRead(t, handler, target, apitest.ListReadOptions{Etag: tag})
	if after.Code != http.StatusOK {
		t.Fatalf("GET %s holding the tag it had before a comment answered %d %s, want 200 and the new answer", target, after.Code, after.Body.String())
	}
	if moved := after.Header().Get("ETag"); moved == "" || moved == tag {
		t.Errorf("GET %s after a comment carries ETag %q, want a tag other than the %s it had before", target, moved, tag)
	}
	if count := apitest.DecodeBody[commentCount](t, after).CommentCount; count <= before {
		t.Errorf("GET %s after a comment answers comment_count %d, want more than the %d it answered before", target, count, before)
	}
}

// TestEachContentCodingHasItsOwnTag holds that a gzip answer and a plain answer of one read carry
// different tags and the tag of one never matches the other (RFC 9110 §8.8.3.3) on the route
// index, an answer well over compressibleMinimum: a reader that names one coding's tag while it
// takes the other is answered that other coding's bytes whole, never a 304 for bytes it does not
// hold.
func TestEachContentCodingHasItsOwnTag(t *testing.T) {
	t.Parallel()
	served := testserver.NewTestHandler(t)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Del("X-Dispatch-User")
		served.ServeHTTP(w, r)
	})
	const target = "/api/v2"
	plain := testserver.ListRead(t, handler, target, apitest.ListReadOptions{})
	plainTag := apitest.ListETagOf(t, plain, "GET "+target)
	if plain.Body.Len() < core.CompressibleMinimumForTest {
		t.Fatalf("GET %s answers %d bytes, under the %d a compressed answer needs", target, plain.Body.Len(), core.CompressibleMinimumForTest)
	}
	gzipped := testserver.ListRead(t, handler, target, apitest.ListReadOptions{Gzip: true})
	gzipTag := apitest.ListETagOf(t, gzipped, "GET "+target+" under gzip")
	if encoding := gzipped.Header().Get("Content-Encoding"); encoding != "gzip" {
		t.Fatalf("GET %s under gzip carries Content-Encoding %q, want gzip: with one coding the test proves nothing", target, encoding)
	}
	if gzipTag == plainTag {
		t.Fatalf("GET %s carries one tag %s plain and under gzip, want one for each coding", target, plainTag)
	}

	for _, read := range []struct {
		name    string
		gzip    bool
		etag    string
		want    int
		wantTag string
	}{
		{"plain naming its own tag (control)", false, plainTag, http.StatusNotModified, plainTag},
		{"under gzip naming its own tag (control)", true, gzipTag, http.StatusNotModified, gzipTag},
		{"under gzip naming the plain answer's tag", true, plainTag, http.StatusOK, gzipTag},
		{"plain naming the gzip answer's tag", false, gzipTag, http.StatusOK, plainTag},
	} {
		answer := testserver.ListRead(t, handler, target, apitest.ListReadOptions{Gzip: read.gzip, Etag: read.etag})
		if answer.Code != read.want || answer.Header().Get("ETag") != read.wantTag {
			t.Errorf("GET %s %s answered %d with ETag %q, want %d with %s", target, read.name, answer.Code,
				answer.Header().Get("ETag"), read.want, read.wantTag)
		}
	}
	for _, read := range []struct {
		gzip bool
		tag  string
		body []byte
	}{
		{false, plainTag, plain.Body.Bytes()},
		{true, gzipTag, gzipped.Body.Bytes()},
	} {
		answer := testserver.ListRead(t, served, target, apitest.ListReadOptions{Gzip: read.gzip, Etag: read.tag})
		if answer.Code != http.StatusOK || answer.Header().Get("ETag") != read.tag ||
			!bytes.Equal(answer.Body.Bytes(), read.body) || answer.Header().Get(callerheadertest.Header) != "" {
			t.Errorf("GET %s with unresolved forwarded sign-in and gzip=%t answered %d, ETag %q, caller %q and %d bytes, want unchanged full 200 without a caller",
				target, read.gzip, answer.Code, answer.Header().Get("ETag"), answer.Header().Get(callerheadertest.Header), answer.Body.Len())
		}
	}
}

func TestAnAnswerThatCarriesItsOwnETagKeepsIt(t *testing.T) {
	t.Parallel()
	_, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	ownTag := testserver.MadeUpRow()
	ownTag.Pattern, ownTag.Versions = "/widgets-with-a-tag", core.OnlyV2ForTest
	ownTag.Handler = func(w http.ResponseWriter, r *http.Request) {
		if core.AnswerNotModifiedForTest(w, r, `"own"`) {
			return
		}
		core.WriteJSON(w, http.StatusOK, []string{"a widget with a tag of its own"})
	}
	ownCacheControl := testserver.MadeUpRow()
	ownCacheControl.Pattern, ownCacheControl.Versions = "/widgets-with-a-cache-control", core.OnlyV2ForTest
	ownCacheControl.Handler = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		core.WriteJSON(w, http.StatusOK, []string{"a widget with a Cache-Control of its own"})
	}
	mux := http.NewServeMux()
	for _, row := range []core.RouteRowForTest{ownTag, ownCacheControl} {
		for _, route := range requestkit.MountRowForTest(row) {
			if !core.ApiRouteTagsItsAnswersForTest(route) {
				t.Fatalf("%s %s is no route the conditional-read layer serves, so the test reads no layer", route.Method, route.Pattern)
			}
			mux.HandleFunc(route.Method+" "+route.Pattern, api.ServerRouteHandlerForTest(served, route))
		}
	}

	const tagged = "/api/v2/widgets-with-a-tag"
	answered := testserver.ListRead(t, mux, tagged, apitest.ListReadOptions{})
	if answered.Code != http.StatusOK || answered.Header().Get("ETag") != `"own"` ||
		answered.Header().Get("Cache-Control") != api.TaggedAnswerCacheControlForTest {
		t.Errorf("GET %s answered %d with ETag %q and Cache-Control %q, want 200 with its handler's \"own\" and %q", tagged,
			answered.Code, answered.Header().Get("ETag"), answered.Header().Get("Cache-Control"), api.TaggedAnswerCacheControlForTest)
	}
	notModified := testserver.ListRead(t, mux, tagged, apitest.ListReadOptions{Etag: `"own"`})
	apitest.RequireNotModified(t, notModified, `"own"`, "GET "+tagged+` naming "own"`)
	if got := notModified.Header().Get("Cache-Control"); got != api.TaggedAnswerCacheControlForTest {
		t.Errorf("GET %s naming \"own\": its 304 carries Cache-Control %q, want %q as its 200 does", tagged, got, api.TaggedAnswerCacheControlForTest)
	}

	const cached = "/api/v2/widgets-with-a-cache-control"
	kept := testserver.ListRead(t, mux, cached, apitest.ListReadOptions{})
	if kept.Code != http.StatusOK || kept.Header().Get("ETag") != apitest.BodyETag(kept.Body.Bytes()) || kept.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("GET %s answered %d with ETag %q and Cache-Control %q, want 200 with the layer's %s and its handler's no-store", cached,
			kept.Code, kept.Header().Get("ETag"), kept.Header().Get("Cache-Control"), apitest.BodyETag(kept.Body.Bytes()))
	}
}

func TestAnErrorThatCarriesItsOwnETagIsNotMadeStorable(t *testing.T) {
	t.Parallel()
	_, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	failing := testserver.MadeUpRow()
	failing.Pattern, failing.Versions, failing.Caller = "/widgets-failing-after-etag", core.OnlyV2ForTest, core.CallerRuleForTest{Kind: core.CallerNoneForTest}
	failing.Handler = func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Dispatch-User") != "" {
			if _, _, err := served.OptionalActor(r); err != nil {
				t.Errorf("resolve the signed-in caller: %v", err)
				return
			}
		}
		if core.AnswerNotModifiedForTest(w, r, `"own"`) {
			return
		}
		core.WriteErrorForTest(w, r, apicode.InternalError, "internal server error")
	}
	mux := http.NewServeMux()
	for _, route := range requestkit.MountRowForTest(failing) {
		if !core.ApiRouteTagsItsAnswersForTest(route) {
			t.Fatalf("%s %s is no route the conditional-read layer serves, so the test reads no layer", route.Method, route.Pattern)
		}
		mux.HandleFunc(route.Method+" "+route.Pattern, api.ServerRouteHandlerForTest(served, route))
	}

	const target = "/api/v2/widgets-failing-after-etag"
	for _, row := range []struct {
		name, login, cacheControl string
		caller                    map[string]any
	}{
		{name: "anonymous"},
		{name: "signed-in", login: "alice", cacheControl: "private, no-store", caller: map[string]any{
			"kind": "user", "person": "alice", "scopes": []any{"person", "approve", "p0", "settings", "issue-create"},
			"sign_in_required": false,
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			answered := apitest.DispatchRequest(t, mux, http.MethodGet, target, nil, row.login)
			if answered.Code != http.StatusInternalServerError {
				t.Fatalf("GET %s answered %d %s, want 500", target, answered.Code, answered.Body.String())
			}
			if answered.Header().Get("ETag") != `"own"` {
				t.Errorf("GET %s answered ETag %q, want its handler's \"own\"", target, answered.Header().Get("ETag"))
			}
			if got := answered.Header().Get("Cache-Control"); got != row.cacheControl {
				t.Errorf("GET %s answered 500 with Cache-Control %q, want %q", target, got, row.cacheControl)
			}
			if row.caller == nil {
				if got := answered.Header().Values(callerheadertest.Header); len(got) != 0 {
					t.Errorf("the anonymous error names a caller: %q", got)
				}
			} else if problem := callerheadertest.Difference(answered.Header().Values(callerheadertest.Header), row.caller); problem != "" {
				t.Error(problem)
			}
		})
	}
}

// TestAVersionReadAnswers304UnderAQuotedTag exercises GET /api/v2/artifacts/{id}/versions/{number}.
// Three of its forms send bytes that are no JSON, which the layer passes as their handler wrote
// them: a file's bytes inline, the same with download=true, and a document's Markdown with
// download=true. Each carries a strong, quoted ETag of its own (versionETag) and answers a reader
// who names it 304 with no body, under the ETag and the Cache-Control of its 200 and none of the
// headers that describe a body, so a browser that keeps the bytes is not sent them again. The tag
// holds the file name Content-Disposition names, so after a rename a reader who holds the bytes
// under the old name is answered them whole under the new one, not a 304 that would keep the old
// name. On GET /api/v1/artifacts/{id}/versions/{number}, a file's ETag is its stored SHA-256,
// bare, a Markdown download carries none, and no If-None-Match is read, `*` included.
func TestAVersionReadAnswers304UnderAQuotedTag(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Files: filestest.NewMemory()})
	issue := testserver.FileIssue(t, handler)
	image := apitest.PngBytes("the pixels a version read answers")
	upload := apitest.MultipartRequest(t, handler, "/api/v1/issues/"+issue+"/artifacts", map[string]string{"name": "shot.png"}, "shot.png", "image/png", image, "alice")
	if upload.Code != http.StatusCreated {
		t.Fatalf("upload shot.png: status=%d body=%s", upload.Code, upload.Body.String())
	}
	file := apitest.DecodeBody[apitest.Uploaded](t, upload).Artifact
	const markdown = "# Notes\n\nThe text a version's download answers.\n"
	document := testserver.CreateIssueDocument(t, handler, issue, "notes.md", markdown)
	testserver.AwaitSettledDocuments(t, database)

	renameFile := func(t *testing.T, name string) {
		t.Helper()
		if _, err := database.Pool.Exec(t.Context(), `update artifacts set name = $2 where id = $1`, file.ID, name); err != nil {
			t.Fatalf("rename the file to %s: %v", name, err)
		}
	}
	renameDocument := func(t *testing.T, name string) {
		t.Helper()
		apitest.CorrectedTitle(t, handler, document.ID, name)
	}
	fileVersion := "/api/v2/artifacts/" + file.ID + "/versions/1"
	for _, read := range []struct {
		name, target, cacheControl string
		body                       []byte
		rename                     func(*testing.T, string)
		renamed                    string
	}{
		{"the file inline", fileVersion, api.TaggedAnswerCacheControlForTest, image, renameFile, "renamed-inline.png"},
		{"the file with download=true", fileVersion + "?download=true", api.TaggedAnswerCacheControlForTest, image, renameFile, "renamed-download.png"},
		{"the document with download=true", "/api/v2/artifacts/" + document.ID + "/versions/1?download=true", api.TaggedAnswerCacheControlForTest, []byte(markdown),
			renameDocument, "renamed-notes.md"},
	} {
		t.Run(read.name, func(t *testing.T) {
			what := "GET " + read.target
			first := testserver.ListRead(t, handler, read.target, apitest.ListReadOptions{})
			tag := apitest.ListETagOf(t, first, what)
			if !apitest.StrongETag(tag) {
				t.Errorf("%s carries ETag %q, want a strong tag: quoted, with no W/", what, tag)
			}
			if !bytes.Equal(first.Body.Bytes(), read.body) {
				t.Errorf("%s answered %q, want the version's bytes %q", what, first.Body.Bytes(), read.body)
			}
			if got := first.Header().Get("Cache-Control"); got != read.cacheControl {
				t.Errorf("%s carries Cache-Control %q, want %q", what, got, read.cacheControl)
			}

			again := testserver.ListRead(t, handler, read.target, apitest.ListReadOptions{Etag: tag})
			apitest.RequireNotModified(t, again, tag, what+" naming its own tag")
			if got := again.Header().Get("Cache-Control"); got != read.cacheControl {
				t.Errorf("%s naming its own tag: its 304 carries Cache-Control %q, want %q as its 200 does", what, got, read.cacheControl)
			}
			for _, describesABody := range []string{"Content-Type", "Content-Length", "Content-Disposition"} {
				if got := again.Header().Values(describesABody); len(got) > 0 {
					t.Errorf("%s naming its own tag: its 304 carries %s %q, want none: it has no body", what, describesABody, got)
				}
			}

			read.rename(t, read.renamed)
			renamed := testserver.ListRead(t, handler, read.target, apitest.ListReadOptions{Etag: tag})
			if renamed.Code != http.StatusOK || !bytes.Equal(renamed.Body.Bytes(), read.body) {
				t.Fatalf("%s after a rename to %s, naming the tag it had before, answered %d with %q, want 200 with the version's bytes",
					what, read.renamed, renamed.Code, renamed.Body.Bytes())
			}
			if moved := renamed.Header().Get("ETag"); !apitest.StrongETag(moved) || moved == tag {
				t.Errorf("%s after a rename to %s carries ETag %q, want a strong tag other than the %s it had before", what, read.renamed, moved, tag)
			}
			if before, after := first.Header().Get("Content-Disposition"), renamed.Header().Get("Content-Disposition"); after == before {
				t.Errorf("%s after a rename to %s carries Content-Disposition %q, the one it had before", what, read.renamed, after)
			}
		})
	}

	stored := files.SHA256(image)
	v1File := "/api/v1/artifacts/" + file.ID + "/versions/1"
	v1First := testserver.ListRead(t, handler, v1File, apitest.ListReadOptions{})
	v1Tag := v1First.Header().Get("ETag")
	if v1First.Code != http.StatusOK || !bytes.Equal(v1First.Body.Bytes(), image) || v1Tag != stored {
		t.Fatalf("GET %s answered %d with %d bytes and ETag %q, want 200 with the image's %d bytes and its stored SHA-256 %s, bare",
			v1File, v1First.Code, v1First.Body.Len(), v1Tag, len(image), stored)
	}
	for _, ifNoneMatch := range []string{v1Tag, "*"} {
		again := testserver.ListRead(t, handler, v1File, apitest.ListReadOptions{Etag: ifNoneMatch})
		if again.Code != http.StatusOK || !bytes.Equal(again.Body.Bytes(), image) || again.Header().Get("ETag") != stored {
			t.Errorf("GET %s naming If-None-Match: %s answered %d with %d bytes and ETag %q, want 200 with the image's %d bytes and ETag %s",
				v1File, ifNoneMatch, again.Code, again.Body.Len(), again.Header().Get("ETag"), len(image), stored)
		}
	}
	v1Download := "/api/v1/artifacts/" + document.ID + "/versions/1?download=true"
	downloaded := testserver.ListRead(t, handler, v1Download, apitest.ListReadOptions{Etag: "*"})
	if downloaded.Code != http.StatusOK || downloaded.Body.String() != markdown || len(downloaded.Header().Values("ETag")) > 0 {
		t.Errorf("GET %s naming If-None-Match: * answered %d with %q and ETag %q, want 200 with the Markdown and no ETag",
			v1Download, downloaded.Code, downloaded.Body.String(), downloaded.Header().Values("ETag"))
	}
}

// TestAVersionReadGivesEachBlockTheSameIDOnEachRead holds that each read of one stored version
// with its blocks, GET /api/v2/artifacts/{id}/versions/{number}?include=blocks and GET /api/v1's
// ?blocks=true, gives each block the same id, so an unchanged version's JSON with include=blocks
// has the same bytes on each read and a reader who holds its tag is answered 304. The stored text
// holds a typed block that names its id, which keeps it, a typed block that names none, as a
// version another build stored can, and a paragraph. The upload writes an id into each typed
// block's opening line, so the test writes that text into version 1's row itself, and inserts a
// version 2 that holds the same unnamed block in another text: the server derives a block's id
// from the artifact and the block, so version 2 gives the unchanged block version 1's id.
func TestAVersionReadGivesEachBlockTheSameIDOnEachRead(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.FileIssue(t, handler)
	const tasks = ":::plan_task{#named steps=\"implementer\"}\nNamed.\n:::\n\n:::plan_task{steps=\"reviewer\"}\nUnnamed.\n:::\n"
	const stored = tasks + "\nA paragraph.\n"
	document := testserver.CreateIssueDocument(t, handler, issue, "plan.md", stored)
	testserver.AwaitSettledDocuments(t, database)
	if written, err := database.Pool.Exec(t.Context(), `update artifact_versions set markdown = $2 where artifact_id = $1 and number = 1`, document.ID, stored); err != nil || written.RowsAffected() != 1 {
		t.Fatalf("store version 1's text with a task that names no id: %v, %d rows; want one", err, written.RowsAffected())
	}
	if plain := apitest.DecodeBody[apitest.VersionBlocksAnswer](t, testserver.ListRead(t, handler, "/api/v1/artifacts/"+document.ID+"/versions/1", apitest.ListReadOptions{})); plain.Markdown != stored {
		t.Fatalf("version 1 answers the text %q, want the stored %q", plain.Markdown, stored)
	}

	ids := func(answer apitest.VersionBlocksAnswer) []string {
		listed := make([]string, len(*answer.Blocks))
		for index, block := range *answer.Blocks {
			listed[index] = block.Type + " " + block.ID
		}
		return listed
	}
	mintedOf := func(t *testing.T, answer apitest.VersionBlocksAnswer, what string) string {
		t.Helper()
		var minted []string
		keptNamed := false
		for _, block := range *answer.Blocks {
			switch {
			case block.Type != "plan_task":
			case block.ID == "named":
				keptNamed = true
			default:
				minted = append(minted, block.ID)
			}
		}
		if !keptNamed || len(minted) != 1 || minted[0] == "" {
			t.Fatalf("%s lists %q, want the task named named under that id and one other task under an id of its own", what, ids(answer))
		}
		return minted[0]
	}

	v2Read := "/api/v2/artifacts/" + document.ID + "/versions/1?include=blocks"
	what := "GET " + v2Read
	first := testserver.ListRead(t, handler, v2Read, apitest.ListReadOptions{})
	tag := apitest.ListETagOf(t, first, what)
	again := testserver.ListRead(t, handler, v2Read, apitest.ListReadOptions{})
	if againTag := apitest.ListETagOf(t, again, what+" read again"); againTag != tag {
		t.Errorf("%s read twice carries ETag %s, then %s, want one tag", what, tag, againTag)
	}
	if !bytes.Equal(first.Body.Bytes(), again.Body.Bytes()) {
		t.Errorf("%s read twice answers two bodies, want the same bytes:\n%s\n%s", what, first.Body.Bytes(), again.Body.Bytes())
	}
	firstAnswer, againAnswer := apitest.DecodeBody[apitest.VersionBlocksAnswer](t, first), apitest.DecodeBody[apitest.VersionBlocksAnswer](t, again)
	if firstAnswer.Blocks == nil || againAnswer.Blocks == nil {
		t.Fatalf("%s answers no blocks key: %s", what, first.Body.Bytes())
	}
	if !slices.Equal(ids(firstAnswer), ids(againAnswer)) {
		t.Errorf("%s read twice lists the blocks %q, then %q, want each block under the same id", what, ids(firstAnswer), ids(againAnswer))
	}
	minted := mintedOf(t, firstAnswer, what)
	apitest.RequireNotModified(t, testserver.ListRead(t, handler, v2Read, apitest.ListReadOptions{Etag: tag}), tag, what+" naming read 1's tag")

	v1Read := "/api/v1/artifacts/" + document.ID + "/versions/1?blocks=true"
	v1First, v1Again := apitest.ReadVersionBlocks(t, handler, v1Read), apitest.ReadVersionBlocks(t, handler, v1Read)
	if !reflect.DeepEqual(*v1First.Blocks, *v1Again.Blocks) {
		t.Errorf("GET %s read twice lists the blocks\n%+v\nthen\n%+v\nwant the same blocks under the same ids", v1Read, *v1First.Blocks, *v1Again.Blocks)
	}
	if !slices.Equal(ids(v1First), ids(firstAnswer)) {
		t.Errorf("GET %s lists the blocks %q, and %s lists %q, want the same ids from one stored text", v1Read, ids(v1First), what, ids(firstAnswer))
	}

	const secondStored = tasks + "\nAnother paragraph.\n"
	if _, err := database.Pool.Exec(t.Context(), `
		insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 2, $2, '[]')
	`, document.ID, secondStored); err != nil {
		t.Fatalf("store version 2 with the same task that names no id: %v", err)
	}
	second := "/api/v2/artifacts/" + document.ID + "/versions/2?include=blocks"
	if other := mintedOf(t, apitest.ReadVersionBlocks(t, handler, second), "GET "+second); other != minted {
		t.Errorf("GET %s gives the task that names no id %s, and version 1 gives it %s, want the one id the artifact and the unchanged block derive", second, other, minted)
	}
}

// TestIfNoneMatchMatchesAListAWeakTagAndAStar holds ifNoneMatchMatches, the one reading of
// If-None-Match for every /api/v2 route, to RFC 9110 §13.1.2: the field is a list over every
// field line, compared weakly, or `*` alone, and a field that does not parse, or names no tag,
// matches nothing, so its read answers 200.
func TestIfNoneMatchMatchesAListAWeakTagAndAStar(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		values []string
		match  bool
	}{
		{"the tag", []string{`"a"`}, true},
		{"the tag marked weak", []string{`W/"a"`}, true},
		{"a list naming the tag", []string{`"b", "a"`}, true},
		{"two field lines, the second naming the tag", []string{`"b"`, `"a"`}, true},
		{"a star", []string{`*`}, true},
		{"an empty field", []string{""}, false},
		{"no field", nil, false},
		{"another tag", []string{`"b"`}, false},
		{"an unquoted tag", []string{`a`}, false},
		{"an unterminated quote", []string{`"a`}, false},
		{"a star inside a list", []string{`"a", *`}, false},
		{"a missing comma", []string{`"a" "b"`}, false},
	} {
		if got := core.IfNoneMatchMatchesForTest(row.values, `"a"`); got != row.match {
			t.Errorf("%s: ifNoneMatchMatches(%q, %q) = %t, want %t", row.name, row.values, `"a"`, got, row.match)
		}
	}
}

// TestACommentListAnswers304ToAListOfTags holds that a route making its own validator reads
// If-None-Match as a list of tags on /api/v2: a reader that holds several answers, and names each
// tag in one If-None-Match, is answered 304 for the one the comment list still stands at.
func TestACommentListAnswers304ToAListOfTags(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	target := "/api/v2/issues/" + apitest.IssueWithComments(t, handler, "TAGLIST", 1) + "/comments"
	testserver.AwaitSettledDocuments(t, database)
	tag := apitest.ListETagOf(t, testserver.ListRead(t, handler, target, apitest.ListReadOptions{}), "GET "+target)
	apitest.RequireNotModified(t, testserver.ListRead(t, handler, target, apitest.ListReadOptions{Etag: `"other", ` + tag}), tag,
		"GET "+target+` naming "other" and its own tag`)
}
