// Package searchorigin names where a Dispatch search came from, so the record each search keeps
// (api's search record) can tell the searches of people and agent sessions from a probe's: the
// source, which is one of the three search routes or the answerer searching for an answer run;
// the caller the authentication layer resolved, as the request's access-log line names it
// (accesslog.Caller); and the client, the User-Agent the request sent. The caller id and the
// client are text the caller wrote, which HTTP lets hold bytes that are not UTF-8 (Latin-1's é,
// 0xE9), and a record's text column refuses such bytes, and U+0000, failing its whole insert. So
// an Origin keeps each as text a column stores, each run of bytes that are not UTF-8, and each
// U+0000, replaced by U+FFFD (text.StorableReplacement), cut to the line's bound as the line cuts
// text (accesslog.Clip): at most 256 bytes, and, for text a column already stores, the very cut
// the line keeps, so the record and the line name one caller and one client.
//
// An Origin's fields are unexported, so api makes one only through FromRoute, ForAnswerRun or
// ForStoredAnswerRun, and api's runSearch takes one as a parameter of its own, so a call that
// names no origin does not build. The zero Origin names no source: it is not Valid, and runSearch
// refuses it at run time and stores no record (Origin).
package searchorigin

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// AnswererSource is the source of a search the answerer runs for an answer run (ForAnswerRun,
// ForStoredAnswerRun): the searches api's goingSearch and the fast tier's goingNamedHit run, and a
// search a route serves on a context that carries such an origin (WithAnswerer). With the three
// routes' paths it is one of the four sources a search's record may hold.
const AnswererSource = "answerer"

// Route is one of the three routes a search is called through, whose path is the source its
// searches record. Its path is unexported, so no package makes a Route of another path: the only
// other Route is the zero one, which names no route, and the origin FromRoute makes of it names no
// source, so it is not Valid and runSearch refuses it.
type Route struct{ path string }

// The three search routes, one value each.
var (
	// V1Search is GET /api/v1/search, which api's (*server).search serves.
	V1Search = Route{"/api/v1/search"}
	// V1SearchResults is GET /api/v1/search/results, which (*server).search serves too, picking
	// this Route or V1Search by the request's path.
	V1SearchResults = Route{"/api/v1/search/results"}
	// V2SearchResults is GET /api/v2/search-results (api's searchResultsV2).
	V2SearchResults = Route{"/api/v2/search-results"}
)

// String is the route's path, the source its searches record, and "" for the zero Route.
func (r Route) String() string { return r.path }

// Sources is every source a search's record may hold. search_records_source_check admits the
// same set, which store's TestEveryEnumerationCheckMatchesItsGoSet holds to this list.
func Sources() []string {
	return []string{V1Search.String(), V1SearchResults.String(), V2SearchResults.String(), AnswererSource}
}

// Origin is where one search came from: its source, its caller's kind and id, and its client.
// The zero Origin names no source and is not Valid. Go lets any package write Origin{}, so the
// type alone cannot keep one from runSearch; runSearch refuses it at run time, before any
// statement, and stores no record.
type Origin struct {
	source     string
	callerKind string
	callerID   string
	client     string
}

// answererKey carries the answerer origin of a run's in-process call (WithAnswerer).
type answererKey struct{}

// FromRoute is the origin of a search that route serves on r. Where r's context carries an
// origin (WithAnswerer), it is that origin, whatever route the call reached. A zero Origin carried
// there is answered as it is, so runSearch refuses the search rather than file it under the route
// the call reached. Otherwise the source is route's path, the caller is the one the authentication
// layer noted on r (accesslog.Caller), and the client is r's User-Agent, each kept as an origin
// keeps text a caller wrote (keep).
func FromRoute(r *http.Request, route Route) Origin {
	if carried, ok := answererOn(r.Context()); ok {
		return carried
	}
	return of(r, route.path)
}

// ForAnswerRun is the origin of each search an answer run makes: the answerer, for the caller and
// the client of asking, the request that asked for the run. Call it while asking is served, before
// the run leaves for a goroutine of its own (api's detached.Go): the caller is read off the
// request's line (accesslog.Caller), which the context such a run takes (api's detachedFrom) masks.
func ForAnswerRun(asking *http.Request) Origin {
	return of(asking, AnswererSource)
}

// ForStoredAnswerRun is the origin ForAnswerRun made of a request served before, rebuilt from the
// caller's kind and id and the client stored of it then (that origin's CallerKind, CallerID and
// Client): a command-bar run keeps them on its going_runs row (api's createGoingRun), since its
// tools search long after the request that started it was answered. A kind stored as "", a row of
// a build that stored none, names the anonymous caller, as accesslog.Caller names a request nothing
// was noted on, and a client stored as "" names none. The id and the client are kept as
// ForAnswerRun keeps them (keep), so the origin holds no more of them than the request's line held,
// and nothing a text column refuses, whatever the row holds.
func ForStoredAnswerRun(callerKind, callerID, client string) Origin {
	if callerKind == "" {
		callerKind = accesslog.KindAnonymous
	}
	return Origin{source: AnswererSource, callerKind: callerKind, callerID: keep(callerID), client: keep(client)}
}

// of is the origin of a search from source for the caller the authentication layer noted on r
// (Caller) and r's User-Agent, each kept as an origin keeps text a caller wrote (keep).
func of(r *http.Request, source string) Origin {
	kind, id := Caller(r.Context())
	return Origin{source: source, callerKind: kind, callerID: id, client: keep(r.UserAgent())}
}

// Caller is the caller of the request ctx serves as a search's origin names it, and so as the
// search's record names it: the kind the authentication layer noted on the request's line
// (accesslog.Caller), and the id kept as an origin keeps it (keep). A reader that compares its
// caller with a record's, as api's opened-hit route does, reads it here, so the two are kept
// alike, an id that is not UTF-8 included.
func Caller(ctx context.Context) (kind, id string) {
	kind, id = accesslog.Caller(ctx)
	return kind, keep(id)
}

// keep is text a caller wrote as an origin stores it: each run of bytes that are not UTF-8, and
// each U+0000, which a text column refuses, replaced by U+FFFD (text.StorableReplacement), then
// cut to the line's bound as the line cuts it (accesslog.Clip), which drops a rune the cut splits,
// so it is storable UTF-8 of at most 256 bytes. For text a column already stores it is Clip's cut
// alone, byte for byte what the line names. accesslog itself keeps such bytes as they came, since
// its line escapes them when it writes the field.
func keep(written string) string {
	return accesslog.Clip(text.StorableReplacement(written))
}

// WithAnswerer is ctx carrying origin, which FromRoute then answers for a search a route serves on
// ctx. It is for a caller that reaches a search route in process for an answer run: with the run's
// answerer origin on its context, that search is recorded as the answerer's for the client that
// asked for the run, not as the route's for the run's user with no client.
func WithAnswerer(ctx context.Context, origin Origin) context.Context {
	return context.WithValue(ctx, answererKey{}, origin)
}

// answererOn is the origin ctx carries (WithAnswerer), and whether it carries one.
func answererOn(ctx context.Context) (Origin, bool) {
	origin, ok := ctx.Value(answererKey{}).(Origin)
	return origin, ok
}

// Source is where the search came from: one of the three routes' paths, AnswererSource, or ""
// for the zero Origin.
func (o Origin) Source() string { return o.source }

// CallerKind is the kind of the search's caller, one of accesslog's caller kinds (KindUser,
// KindToken, KindAnonymous and the rest), as the request's line names it.
func (o Origin) CallerKind() string { return o.callerKind }

// CallerID is the search's caller as the request's line names it, kept as an origin keeps text a
// caller wrote (keep); "" for the shared token, an anonymous caller and the zero Origin.
func (o Origin) CallerID() string { return o.callerID }

// Client is the User-Agent of the request the search came from (for an answer run's, the request
// that asked for the run), kept as an origin keeps text a caller wrote (keep); "" where it sent
// none.
func (o Origin) Client() string { return o.client }

// Valid reports whether o names a source, which every origin FromRoute makes of one of the three
// routes and every origin ForAnswerRun or ForStoredAnswerRun makes does, whatever its caller and
// client. The zero Origin names none, so it is not valid, and runSearch refuses it (Origin).
func (o Origin) Valid() bool { return o.source != "" }
