package searchorigin_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/searchorigin"
)

// long is 300 bytes of text a caller wrote, a three-byte character across byte 256, which the
// request's line cuts (accesslog.Clip): an origin keeps the same cut of it.
var long = strings.Repeat("a", 255) + "€" + strings.Repeat("b", 42)

// latin1 is text a caller wrote that is not UTF-8, Latin-1's é (0xE9) where UTF-8 wants two bytes,
// which an origin keeps as valid UTF-8 with U+FFFD in the byte's place (keptLatin1).
const latin1, keptLatin1 = "dispatch/1.4.0 (caf\xe9)", "dispatch/1.4.0 (caf\uFFFD)"

// longLatin1 is 300 bytes that are not UTF-8, 0xE9 at byte 255: U+FFFD, three bytes, takes its
// place and then lies across byte 256, so the line's cut drops it and an origin keeps the 254
// bytes before it (keptLongLatin1), valid UTF-8 within the bound.
var longLatin1, keptLongLatin1 = strings.Repeat("a", 254) + "\xe9" + strings.Repeat("b", 45), strings.Repeat("a", 254)

// request is a request of method to path that sends agent as its User-Agent, and none where agent
// is empty, as a run's in-process call sends none.
func request(method, path, agent string) *http.Request {
	r := httptest.NewRequest(method, path, nil)
	if agent != "" {
		r.Header.Set("User-Agent", agent)
	}
	return r
}

// served is the origin read makes of r while a route serves it: r goes through accesslog.Handler,
// which gives it the line the authentication layer names its caller on, and the handler notes
// kind and id there, as that layer does (nothing where kind is empty), before read reads r.
func served(r *http.Request, kind, id string, read func(*http.Request) searchorigin.Origin) searchorigin.Origin {
	var origin searchorigin.Origin
	accesslog.Handler(r.URL.Path, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if kind != "" {
			accesslog.Note(r.Context(), kind, id)
		}
		origin = read(r)
	})).ServeHTTP(httptest.NewRecorder(), r)
	return origin
}

// fromRoute reads a request as FromRoute does for route.
func fromRoute(route searchorigin.Route) func(*http.Request) searchorigin.Origin {
	return func(r *http.Request) searchorigin.Origin { return searchorigin.FromRoute(r, route) }
}

// fields are an origin's four fields, as its accessors read them.
type fields struct{ source, callerKind, callerID, client string }

func fieldsOf(origin searchorigin.Origin) fields {
	return fields{origin.Source(), origin.CallerKind(), origin.CallerID(), origin.Client()}
}

// A search a route serves names that route's path as its source, which is one of the four
// sources a search's record may hold, the caller the authentication layer noted on the request,
// and the request's User-Agent as its client; a request nothing was noted on is the anonymous
// caller's, and the caller id and the client are cut as the request's line cuts them, made valid
// UTF-8 first where the caller sent bytes that are not, so a record's text column takes them.
func TestFromRouteNamesItsRouteTheCallerAndTheUserAgent(t *testing.T) {
	for _, row := range []struct {
		name            string
		route           searchorigin.Route
		path            string
		kind, id, agent string
		want            fields
	}{
		{"a person on GET /api/v1/search", searchorigin.V1Search, "/api/v1/search",
			accesslog.KindUser, "ada@example.com", "Mozilla/5.0 (X11; Linux x86_64)",
			fields{"/api/v1/search", "user", "ada@example.com", "Mozilla/5.0 (X11; Linux x86_64)"}},
		{"a personal token on GET /api/v1/search/results", searchorigin.V1SearchResults, "/api/v1/search/results",
			accesslog.KindToken, "ada@example.com", "dispatch/1.4.0 (example-plugin)",
			fields{"/api/v1/search/results", "token", "ada@example.com", "dispatch/1.4.0 (example-plugin)"}},
		{"the shared token on GET /api/v2/search-results", searchorigin.V2SearchResults, "/api/v2/search-results",
			accesslog.KindSharedToken, "", "Bun/1.3.0",
			fields{"/api/v2/search-results", "shared-token", "", "Bun/1.3.0"}},
		{"a caller nothing noted, with no User-Agent", searchorigin.V1Search, "/api/v1/search",
			"", "", "",
			fields{"/api/v1/search", "anonymous", "", ""}},
		{"a caller id and a User-Agent of 300 bytes", searchorigin.V2SearchResults, "/api/v2/search-results",
			accesslog.KindSession, long, long,
			fields{"/api/v2/search-results", "session", accesslog.Clip(long), accesslog.Clip(long)}},
		{"a caller id and a User-Agent that are not UTF-8", searchorigin.V1Search, "/api/v1/search",
			accesslog.KindUser, latin1, latin1,
			fields{"/api/v1/search", "user", keptLatin1, keptLatin1}},
		{"a caller id and a User-Agent of 300 bytes that are not UTF-8", searchorigin.V1SearchResults, "/api/v1/search/results",
			accesslog.KindSession, longLatin1, longLatin1,
			fields{"/api/v1/search/results", "session", keptLongLatin1, keptLongLatin1}},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := row.route.String(); got != row.path {
				t.Fatalf("the route's string form = %q, want its path %q", got, row.path)
			}
			origin := served(request(http.MethodGet, row.path, row.agent), row.kind, row.id, fromRoute(row.route))
			if got := fieldsOf(origin); got != row.want {
				t.Errorf("FromRoute's source, caller kind, caller id and client = %+v, want %+v", got, row.want)
			}
			if !origin.Valid() {
				t.Error("FromRoute's origin is not valid")
			}
		})
	}
}

// A caller that reaches a search route in process for an answer run carries the run's answerer
// origin on that request's context (WithAnswerer), the request being the run's user's and sending
// no User-Agent. FromRoute answers that origin: the answerer, with the caller and the client of
// the request that asked, not the route the call reached nor the caller it reached it as. The same
// in-process call without it names its route and its own caller.
func TestFromRoutePrefersTheAnswererOriginItsContextCarries(t *testing.T) {
	asked := served(request(http.MethodPost, "/api/v1/going/runs", "dispatch/1.4.0 (example-plugin)"),
		accesslog.KindToken, "ada@example.com", searchorigin.ForAnswerRun)
	if want := (fields{"answerer", "token", "ada@example.com", "dispatch/1.4.0 (example-plugin)"}); fieldsOf(asked) != want {
		t.Fatalf("the asking request's origin = %+v, want %+v", fieldsOf(asked), want)
	}
	for _, route := range []searchorigin.Route{searchorigin.V1Search, searchorigin.V1SearchResults, searchorigin.V2SearchResults} {
		t.Run(route.String(), func(t *testing.T) {
			inProcess := request(http.MethodGet, route.String(), "").WithContext(searchorigin.WithAnswerer(context.Background(), asked))
			if got := served(inProcess, accesslog.KindUser, "bob@example.com", fromRoute(route)); got != asked {
				t.Errorf("FromRoute of an in-process call carrying the run's origin = %+v, want that origin %+v", fieldsOf(got), fieldsOf(asked))
			}
			alone := served(request(http.MethodGet, route.String(), ""), accesslog.KindUser, "bob@example.com", fromRoute(route))
			if got, want := fieldsOf(alone), (fields{route.String(), "user", "bob@example.com", ""}); got != want {
				t.Errorf("FromRoute of an in-process call carrying no origin = %+v, want %+v", got, want)
			}
		})
	}
}

// An answer run's searches are the answerer's, source answerer, whichever route asked for the
// run, and each names the caller and the User-Agent of the request that asked, read while that
// request is served, cut as the request's line cuts them and made valid UTF-8 first where they
// are not.
func TestForAnswerRunNamesTheAnswererAndTheAskingClient(t *testing.T) {
	for _, row := range []struct {
		name            string
		path            string
		kind, id, agent string
		want            fields
	}{
		{"a person through POST /api/v1/going/requests", "/api/v1/going/requests",
			accesslog.KindUser, "ada@example.com", "Mozilla/5.0 (X11; Linux x86_64)",
			fields{"answerer", "user", "ada@example.com", "Mozilla/5.0 (X11; Linux x86_64)"}},
		{"an agent session through POST /api/v2/going-requests", "/api/v2/going-requests",
			accesslog.KindSession, "session-0123456789abcdef", "pi-envoy/1.4.0",
			fields{"answerer", "session", "session-0123456789abcdef", "pi-envoy/1.4.0"}},
		{"a caller nothing noted, with no User-Agent", "/api/v1/going/requests",
			"", "", "",
			fields{"answerer", "anonymous", "", ""}},
		{"a caller id and a User-Agent of 300 bytes", "/api/v2/going-requests",
			accesslog.KindSession, long, long,
			fields{"answerer", "session", accesslog.Clip(long), accesslog.Clip(long)}},
		{"a caller id and a User-Agent that are not UTF-8", "/api/v1/going/requests",
			accesslog.KindUser, latin1, latin1,
			fields{"answerer", "user", keptLatin1, keptLatin1}},
		{"a caller id and a User-Agent of 300 bytes that are not UTF-8", "/api/v2/going-requests",
			accesslog.KindSession, longLatin1, longLatin1,
			fields{"answerer", "session", keptLongLatin1, keptLongLatin1}},
	} {
		t.Run(row.name, func(t *testing.T) {
			origin := served(request(http.MethodPost, row.path, row.agent), row.kind, row.id, searchorigin.ForAnswerRun)
			if got := fieldsOf(origin); got != row.want {
				t.Errorf("ForAnswerRun's source, caller kind, caller id and client = %+v, want %+v", got, row.want)
			}
			if origin.Source() != searchorigin.AnswererSource {
				t.Errorf("ForAnswerRun's source = %q, want searchorigin.AnswererSource %q", origin.Source(), searchorigin.AnswererSource)
			}
			if !origin.Valid() {
				t.Error("ForAnswerRun's origin is not valid")
			}
		})
	}
}

// Go lets any package write searchorigin.Origin{}, so the type cannot keep a zero origin from
// runSearch, and Valid is what runSearch refuses one by. The zero Origin names no source and is
// not valid; neither is the origin FromRoute makes of the zero Route, which names no route, nor
// the zero Origin a context carries in place of a run's, which FromRoute answers as it is rather
// than file the search under the route the call reached. An origin a constructor makes of one of
// the three routes, or for an answer run, is valid whatever its caller and client, an anonymous
// caller with no User-Agent included: its source is what makes it one.
func TestTheZeroOriginIsNotValid(t *testing.T) {
	zero := searchorigin.Origin{}
	if zero.Valid() {
		t.Error("the zero Origin is valid")
	}
	if got := fieldsOf(zero); got != (fields{}) {
		t.Errorf("the zero Origin's fields = %+v, want none", got)
	}
	for name, origin := range map[string]searchorigin.Origin{
		"FromRoute of the zero Route": served(request(http.MethodGet, "/api/v1/search", "Bun/1.3.0"),
			accesslog.KindUser, "ada@example.com", fromRoute(searchorigin.Route{})),
		"FromRoute of a call carrying the zero Origin": served(
			request(http.MethodGet, "/api/v1/search", "").WithContext(searchorigin.WithAnswerer(context.Background(), searchorigin.Origin{})),
			accesslog.KindUser, "ada@example.com", fromRoute(searchorigin.V1Search)),
	} {
		if origin.Valid() || origin.Source() != "" {
			t.Errorf("%s is valid, or names the source %q; want an origin that is not valid and names none", name, origin.Source())
		}
	}
	for name, origin := range map[string]searchorigin.Origin{
		"FromRoute of /api/v1/search":         served(request(http.MethodGet, "/api/v1/search", ""), "", "", fromRoute(searchorigin.V1Search)),
		"FromRoute of /api/v1/search/results": served(request(http.MethodGet, "/api/v1/search/results", ""), "", "", fromRoute(searchorigin.V1SearchResults)),
		"FromRoute of /api/v2/search-results": served(request(http.MethodGet, "/api/v2/search-results", ""), "", "", fromRoute(searchorigin.V2SearchResults)),
		"ForAnswerRun":                        served(request(http.MethodPost, "/api/v1/going/requests", ""), "", "", searchorigin.ForAnswerRun),
	} {
		if !origin.Valid() {
			t.Errorf("%s for an anonymous caller with no User-Agent is not valid", name)
		}
	}
}
