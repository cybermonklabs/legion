package searchorigin

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const AnswererSource = "answerer"

const sessionDigestChars = 22

// SessionDigest is how a search's record holds the session that searched: the first 22 characters of
// the URL-safe base64 of the SHA-256 of its whole id, 132 bits. SessionDigestSQL computes the same in
// SQL for the reader's session. Every digest takes 22 bytes whatever the id, and two ids that begin
// alike are two sessions.
func SessionDigest(session string) string {
	sum := sha256.Sum256([]byte(session))
	return base64.RawURLEncoding.EncodeToString(sum[:])[:sessionDigestChars]
}

// SessionDigestSQL is SessionDigest of the text that the SQL expression session gives, and null for
// an empty or a null text.
func SessionDigestSQL(session string) string {
	return `left(translate(encode(sha256(convert_to(nullif(` + session + `, ''), 'UTF8')), 'base64'), '+/', '-_'), ` +
		strconv.Itoa(sessionDigestChars) + `)`
}

type Route struct{ path string }

var (
	V1Search        = Route{"/api/v1/search"}
	V1SearchResults = Route{"/api/v1/search/results"}
	V2SearchResults = Route{"/api/v2/search-results"}
)

func (r Route) String() string { return r.path }

type Origin struct {
	source        string
	callerKind    string
	callerID      string
	actingSession string
	client        string
}

type answererKey struct{}

func FromRoute(r *http.Request, route Route) Origin {
	if carried, ok := answererOn(r.Context()); ok {
		return carried
	}
	return of(r, route.path)
}

func ForAnswerRun(asking *http.Request) Origin {
	return of(asking, AnswererSource)
}

func ForStoredRun(callerKind, callerID, client string) Origin {
	return Origin{source: AnswererSource, callerKind: callerKind, callerID: callerID, client: client}
}

func of(r *http.Request, source string) Origin {
	kind, id := Caller(r.Context())
	return Origin{source: source, callerKind: kind, callerID: id,
		actingSession: keepSession(makerSession(r.Context())), client: accesslog.ClipShown(text.StorableReplacement(r.UserAgent()))}
}

func makerSession(ctx context.Context) string {
	if proved := accesslog.ProvedSession(ctx); proved != "" {
		return proved
	}
	return accesslog.ChargedSession(ctx)
}

func Caller(ctx context.Context) (kind, id string) {
	kind, id = accesslog.Caller(ctx)
	return kind, keepID(id)
}

func keepID(id string) string {
	return accesslog.ClipID(text.StorableReplacement(id))
}

func keepSession(session string) string {
	if session == "" || text.StorableReplacement(session) != session || strings.ContainsRune(session, utf8.RuneError) {
		return ""
	}
	return SessionDigest(session)
}

func WithAnswerer(ctx context.Context, origin Origin) context.Context {
	return context.WithValue(ctx, answererKey{}, origin)
}

func answererOn(ctx context.Context) (Origin, bool) {
	origin, ok := ctx.Value(answererKey{}).(Origin)
	return origin, ok
}

func (o Origin) Source() string { return o.source }

func (o Origin) CallerKind() string { return o.callerKind }

func (o Origin) CallerID() string { return o.callerID }

func (o Origin) ActingSession() string { return o.actingSession }

func (o Origin) Client() string { return o.client }

func (o Origin) Valid() bool { return o.source != "" }
