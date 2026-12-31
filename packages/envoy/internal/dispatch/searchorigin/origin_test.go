package searchorigin_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/credentialform"
	"github.com/sjawhar/envoy/internal/credentialform/credentialformtest"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
)

var long = strings.Repeat("a", 255) + "€" + strings.Repeat("b", 42)

const latin1, keptLatin1 = "dispatch/1.4.0 (caf\xe9)", "dispatch/1.4.0 (caf\uFFFD)"

var longLatin1, keptLongLatin1 = strings.Repeat("a", 254) + "\xe9" + strings.Repeat("b", 45), strings.Repeat("a", 254)

func request(method, path, agent string) *http.Request {
	r := httptest.NewRequest(method, path, nil)
	if agent != "" {
		r.Header.Set("User-Agent", agent)
	}
	return r
}

func served(r *http.Request, kind, id string, read func(*http.Request) searchorigin.Origin) searchorigin.Origin {
	var origin searchorigin.Origin
	accesslog.HandlerOn(r.URL.Path, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if kind != "" {
			accesslog.Note(r.Context(), kind, id)
		}
		origin = read(r)
	}), nil, nil, nil).ServeHTTP(httptest.NewRecorder(), r)
	return origin
}

func fromRoute(route searchorigin.Route) func(*http.Request) searchorigin.Origin {
	return func(r *http.Request) searchorigin.Origin { return searchorigin.FromRoute(r, route) }
}

type fields struct{ source, callerKind, callerID, actingSession, client string }

func fieldsOf(origin searchorigin.Origin) fields {
	return fields{origin.Source(), origin.CallerKind(), origin.CallerID(), origin.ActingSession(), origin.Client()}
}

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
			fields{"/api/v1/search", "user", "ada@example.com", "", "Mozilla/5.0 (X11; Linux x86_64)"}},
		{"a personal token on GET /api/v1/search/results", searchorigin.V1SearchResults, "/api/v1/search/results",
			accesslog.KindToken, "ada@example.com", "dispatch/1.4.0 (example-plugin)",
			fields{"/api/v1/search/results", "token", "ada@example.com", "", "dispatch/1.4.0 (example-plugin)"}},
		{"the shared token on GET /api/v2/search-results", searchorigin.V2SearchResults, "/api/v2/search-results",
			accesslog.KindSharedToken, "", "Bun/1.3.0",
			fields{"/api/v2/search-results", "shared-token", "", "", "Bun/1.3.0"}},
		{"a caller nothing noted, with no User-Agent", searchorigin.V1Search, "/api/v1/search",
			"", "", "",
			fields{"/api/v1/search", "anonymous", "", "", ""}},
		{"a caller id and a User-Agent of 300 bytes", searchorigin.V2SearchResults, "/api/v2/search-results",
			accesslog.KindSession, long, long,
			fields{"/api/v2/search-results", "session", accesslog.ClipID(long), searchorigin.SessionDigest(long), accesslog.ClipID(long)}},
		{"a caller id and a User-Agent that are not UTF-8", searchorigin.V1Search, "/api/v1/search",
			accesslog.KindUser, latin1, latin1,
			fields{"/api/v1/search", "user", keptLatin1, "", keptLatin1}},
		{"a caller id and a User-Agent of 300 bytes that are not UTF-8", searchorigin.V1SearchResults, "/api/v1/search/results",
			accesslog.KindSession, longLatin1, longLatin1,
			fields{"/api/v1/search/results", "session", keptLongLatin1, "", keptLongLatin1}},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := row.route.String(); got != row.path {
				t.Fatalf("the route's string form = %q, want its path %q", got, row.path)
			}
			origin := served(request(http.MethodGet, row.path, row.agent), row.kind, row.id, fromRoute(row.route))
			if got := fieldsOf(origin); got != row.want {
				t.Errorf("FromRoute's source, caller kind, caller id, acting session and client = %+v, want %+v", got, row.want)
			}
			if !origin.Valid() {
				t.Error("FromRoute's origin is not valid")
			}
		})
	}
}

func TestAnOriginMasksItsClientAndNeverWhoTheCallerIs(t *testing.T) {
	token := credentialformtest.Planteds(t)[0].Text
	for _, id := range []string{"ts" + "key-alice@example.org", "ts" + "key-bob@example.org"} {
		origin := served(request(http.MethodGet, "/api/v2/search-results", "client/1 "+token), accesslog.KindSession, id, fromRoute(searchorigin.V2SearchResults))
		if got, want := fieldsOf(origin), (fields{"/api/v2/search-results", "session", id, searchorigin.SessionDigest(id), "client/1 " + credentialform.Mark}); got != want {
			t.Errorf("the search of %s has the origin %+v, want %+v", id, got, want)
		}
	}
}

func TestFromRoutePrefersTheAnswererOriginItsContextCarries(t *testing.T) {
	asked := served(request(http.MethodPost, "/api/v1/going/runs", "dispatch/1.4.0 (example-plugin)"),
		accesslog.KindToken, "ada@example.com", searchorigin.ForAnswerRun)
	if want := (fields{"answerer", "token", "ada@example.com", "", "dispatch/1.4.0 (example-plugin)"}); fieldsOf(asked) != want {
		t.Fatalf("the asking request's origin = %+v, want %+v", fieldsOf(asked), want)
	}
	for _, route := range []searchorigin.Route{searchorigin.V1Search, searchorigin.V1SearchResults, searchorigin.V2SearchResults} {
		t.Run(route.String(), func(t *testing.T) {
			inProcess := request(http.MethodGet, route.String(), "").WithContext(searchorigin.WithAnswerer(context.Background(), asked))
			if got := served(inProcess, accesslog.KindUser, "bob@example.com", fromRoute(route)); got != asked {
				t.Errorf("FromRoute of an in-process call carrying the run's origin = %+v, want that origin %+v", fieldsOf(got), fieldsOf(asked))
			}
			alone := served(request(http.MethodGet, route.String(), ""), accesslog.KindUser, "bob@example.com", fromRoute(route))
			if got, want := fieldsOf(alone), (fields{route.String(), "user", "bob@example.com", "", ""}); got != want {
				t.Errorf("FromRoute of an in-process call carrying no origin = %+v, want %+v", got, want)
			}
		})
	}
}

func TestForAnswerRunNamesTheAnswererAndTheAskingClient(t *testing.T) {
	for _, row := range []struct {
		name            string
		path            string
		kind, id, agent string
		want            fields
	}{
		{"a person who asks a question", "/api/v2/going-requests",
			accesslog.KindUser, "ada@example.com", "Mozilla/5.0 (X11; Linux x86_64)",
			fields{"answerer", "user", "ada@example.com", "", "Mozilla/5.0 (X11; Linux x86_64)"}},
		{"an agent session through POST /api/v2/going-requests", "/api/v2/going-requests",
			accesslog.KindSession, "session-0123456789abcdef", "pi-envoy/1.4.0",
			fields{"answerer", "session", "session-0123456789abcdef", searchorigin.SessionDigest("session-0123456789abcdef"), "pi-envoy/1.4.0"}},
		{"a caller nothing noted, with no User-Agent", "/api/v2/going-requests",
			"", "", "",
			fields{"answerer", "anonymous", "", "", ""}},
		{"a caller id and a User-Agent of 300 bytes", "/api/v2/going-requests",
			accesslog.KindSession, long, long,
			fields{"answerer", "session", accesslog.ClipID(long), searchorigin.SessionDigest(long), accesslog.ClipID(long)}},
		{"a caller id and a User-Agent that are not UTF-8", "/api/v2/going-requests",
			accesslog.KindUser, latin1, latin1,
			fields{"answerer", "user", keptLatin1, "", keptLatin1}},
		{"a caller id and a User-Agent of 300 bytes that are not UTF-8", "/api/v2/going-requests",
			accesslog.KindSession, longLatin1, longLatin1,
			fields{"answerer", "session", keptLongLatin1, "", keptLongLatin1}},
	} {
		t.Run(row.name, func(t *testing.T) {
			origin := served(request(http.MethodPost, row.path, row.agent), row.kind, row.id, searchorigin.ForAnswerRun)
			if got := fieldsOf(origin); got != row.want {
				t.Errorf("ForAnswerRun's source, caller kind, caller id, acting session and client = %+v, want %+v", got, row.want)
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

// A search by a broker token names the person it acts for and, beside them, the session it proved,
// also where a delegated token's request is charged to the daemon that sends it.
// The origin of a stored answer run holds what the run stored of its asker, which names no session.
func TestAnOriginNamesTheSessionOfABrokerTokenBesideItsPerson(t *testing.T) {
	origin := served(request(http.MethodGet, "/api/v1/search", "pi-envoy/1.4.0"), "", "", func(r *http.Request) searchorigin.Origin {
		accesslog.NoteBrokerToken(r.Context(), "ada@example.com", "ses_b1c2d3e4f5a6", "ses_b1c2d3e4f5a6")
		return searchorigin.FromRoute(r, searchorigin.V1Search)
	})
	if got, want := fieldsOf(origin), (fields{"/api/v1/search", "broker-token", "ada@example.com", searchorigin.SessionDigest("ses_b1c2d3e4f5a6"), "pi-envoy/1.4.0"}); got != want {
		t.Errorf("a broker token's search has the origin %+v, want %+v", got, want)
	}
	var charged string
	delegated := served(request(http.MethodGet, "/api/v2/search-results", "legion-daemon/1.4.0"), "", "", func(r *http.Request) searchorigin.Origin {
		accesslog.NoteBrokerToken(r.Context(), "ada@example.com", "ses_b1c2d3e4f5a6", "legion-daemon:ACME")
		charged = accesslog.ChargedSession(r.Context())
		return searchorigin.FromRoute(r, searchorigin.V2SearchResults)
	})
	if got, want := fieldsOf(delegated), (fields{"/api/v2/search-results", "broker-token", "ada@example.com", searchorigin.SessionDigest("ses_b1c2d3e4f5a6"), "legion-daemon/1.4.0"}); got != want {
		t.Errorf("a delegated token's search has the origin %+v, want %+v: the session the token proved, not the daemon's", got, want)
	}
	if charged != "legion-daemon:ACME" {
		t.Errorf("a delegated token's request is charged to %q, want the daemon that sends it", charged)
	}
	stored := searchorigin.ForStoredRun(accesslog.KindBrokerToken, "ada@example.com", "pi-envoy/1.4.0")
	if got, want := fieldsOf(stored), (fields{"answerer", "broker-token", "ada@example.com", "", "pi-envoy/1.4.0"}); got != want {
		t.Errorf("a stored run's search has the origin %+v, want %+v", got, want)
	}
}

// A search's origin keeps the session that searched as a digest of its whole id, so two ids that
// begin alike are two sessions, also where one is the first 256 bytes of the other, which is what
// the access log keeps of it. An id that a column cannot store as it is, or that holds U+FFFD, which
// a reader's session in JSON can stand for, is kept as no session, however few of its bytes are
// UTF-8.
func TestAnOriginKeepsASessionAsADigestOfItsWholeID(t *testing.T) {
	longest := "ses_" + strings.Repeat("k", 295) + "1"
	beginning := longest[:256]
	for _, row := range []struct {
		name, session string
		kept          bool
	}{
		{"an id of 300 bytes", longest, true},
		{"its first 256 bytes, which the access log keeps of it", beginning, true},
		{"another id that differs from it only in its last byte", longest[:299] + "2", true},
		{"an id of 2,000 bytes", "ses_" + strings.Repeat("k", 1996), true},
		{"an id that is not UTF-8", "ses_caf\xe9", false},
		{"an id whose bytes past its first 200 are not UTF-8 but its last", longest[:200] + strings.Repeat("\xff", 56) + "y", false},
		{"an id of 256 bytes that are UTF-8 and then bytes that are not", beginning + strings.Repeat("\xff", 300), false},
		{"an id that holds U+0000", "ses_a\x00b", false},
		{"an id that holds U+FFFD", "ses_caf\uFFFD", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			origin := served(request(http.MethodGet, "/api/v1/search", "pi-envoy/1.4.0"), "", "", func(r *http.Request) searchorigin.Origin {
				accesslog.NoteBrokerToken(r.Context(), "ada@example.com", row.session, row.session)
				return searchorigin.FromRoute(r, searchorigin.V1Search)
			})
			want := ""
			if row.kept {
				want = searchorigin.SessionDigest(row.session)
			}
			if got := origin.ActingSession(); got != want || (row.kept && len(got) != 22) {
				t.Errorf("a broker token that proved a session of %d bytes has the acting session %q, want %q", len(row.session), got, want)
			}
		})
	}
	digests := map[string]string{}
	for _, session := range []string{longest, beginning, longest[:299] + "2", longest[:200], beginning[:252]} {
		if other, held := digests[searchorigin.SessionDigest(session)]; held {
			t.Errorf("the ids of %d and %d bytes that begin alike have one digest", len(other), len(session))
		}
		digests[searchorigin.SessionDigest(session)] = session
	}
}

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
		"ForAnswerRun":                        served(request(http.MethodPost, "/api/v2/going-requests", ""), "", "", searchorigin.ForAnswerRun),
	} {
		if !origin.Valid() {
			t.Errorf("%s for an anonymous caller with no User-Agent is not valid", name)
		}
	}
}
