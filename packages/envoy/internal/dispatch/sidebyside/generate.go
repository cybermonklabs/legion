package sidebyside

import (
	"encoding/json"
	"maps"
	"mime"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"time"
)

// Kind names what a request of the record is sent to show.
type Kind string

// The kinds of a drive's own requests.
const (
	KindCaller Kind = "the valid request as each caller"
	KindStep   Kind = "a tour step"
	KindMix    Kind = "a request of the mix's plan"
)

// The kinds Generate makes from a route's declaration and its valid request.
const (
	KindSession        Kind = "?session="
	KindUnknownKey     Kind = "an unknown query key"
	KindUnknownMember  Kind = "an unknown body member"
	KindMissingMember  Kind = "a required member missing"
	KindMissingRecord  Kind = "a missing record"
	KindPastLimit      Kind = "a body past its limit"
	KindKeyRepeated    Kind = "the same Idempotency-Key twice"
	KindKeyReused      Kind = "the same Idempotency-Key with another body"
	KindKeyInvalid     Kind = "an Idempotency-Key of no form a route takes"
	KindOptionalKey    Kind = "an optional query key absent, present or empty"
	KindSort           Kind = "a sort"
	KindRepeatedKey    Kind = "a repeated query key"
	KindUnstorable     Kind = "a query value no column stores"
	KindNoItem         Kind = "a read that matches no item"
	KindPastTime       Kind = "a past-time read"
	KindHeader         Kind = "a request header the handler reads"
	KindStale          Kind = "text read before its document was deleted"
	KindMalformedQuery Kind = "a malformed query"
	KindRefusedBody    Kind = "a refused body"
	KindTwoRefusals    Kind = "a request two layers refuse"
	KindOtherWriter    Kind = "a body that names another writer than its token's session"
	KindLongText       Kind = "a text past its cap"
	KindOddValue       Kind = "a body member's odd value"
)

// The kinds package api's recorder makes beside them.
const (
	KindCredential Kind = "a credential the caller record holds no answer to"
	KindRefusal    Kind = "a refusal the route declares"
)

// The states of what a request names in which the recorder sends a route's valid request, each a
// Detail of KindRefusal.
const (
	StateDeletedDocument = "a deleted document"
	StateSharedPrefix    = "an id that two records begin with"
	StateDeletedPost     = "a deleted comment or message"
	StateClosedIssue     = "a closed issue"
	StateAnsweredAsk     = "an answered ask"
	StateFile            = "a file that is no document"
	StateUnloadable      = "a document whose history does not load"
	StateNewerContent    = "a document holding an element of a newer build"
	StateOutsideSchema   = "a document outside the schema"
)

// DeclaredKinds are the kinds Generate makes for each route or names with the reason it cannot.
var DeclaredKinds = []Kind{KindSession, KindUnknownKey, KindUnknownMember, KindMissingMember, KindMissingRecord, KindPastLimit,
	KindKeyRepeated, KindKeyReused, KindKeyInvalid, KindOptionalKey, KindSort, KindRepeatedKey, KindUnstorable, KindNoItem, KindPastTime, KindHeader, KindStale, KindMalformedQuery,
	KindRefusedBody, KindTwoRefusals, KindOtherWriter, KindLongText, KindOddValue}

// The callers a generated request is sent as in place of the one its route admits, as package api's
// callers name them.
const (
	CallerNone         = "none"
	CallerSession      = "session-own"
	CallerElsewhere    = "session-elsewhere"
	CallerReadOnly     = "read-only"
	CallerOtherSession = "session-other"
	CallerOutsider     = "outsider"
)

// The names no seed holds a row of.
const (
	MissingID      = "00000000-0000-4000-8000-00000000dead"
	missingProject = "NOPE"
	missingIssue   = "NOPE-9"
	missingSession = "ses_side_by_side_none"
	missingName    = "zz-none"
)

const (
	generatedSession = "ses_side_by_side_0001"
	undeclaredName   = "zz_undeclared"
	refusedJSON      = `{"`
	jsonType         = "application/json"
	keyHeader        = "Idempotency-Key"
	buildHeader      = "Dispatch-Web-Build"
	deleteCount      = "delete_count"
	timeSample       = "2026-12-01T00:00:00Z"
	longText         = 70_000
)

// Template is a route's valid request, of which a generated request changes one place.
type Template struct {
	Method, Target string
	Header         http.Header
	Type           string
	Body           []byte
	Pad            *Pad
}

// Pad makes a long body out of a short one: Filler, Count times, at the offset At. The record holds
// the short body and the pad, since the longest bodies are some tens of megabytes.
type Pad struct {
	At     int    `json:"at"`
	Count  int64  `json:"count"`
	Filler string `json:"filler"`
}

// Of answers body with the filler in its place, and body itself where p is nil.
func (p *Pad) Of(body []byte) []byte {
	if p == nil {
		return body
	}
	long := make([]byte, 0, int64(len(body))+p.Count*int64(len(p.Filler)))
	long = append(long, body[:p.At]...)
	for range p.Count {
		long = append(long, p.Filler...)
	}
	return append(long, body[p.At:]...)
}

// Variant is one generated request: Make changes the route's valid request into it.
type Variant struct {
	Kind    Kind
	Detail  string
	As      string
	Follows bool
	Make    func(Template) Template
}

// Unmade is a kind, or one request of it, that a route's declaration gives nothing to make from.
type Unmade struct {
	Kind   Kind   `json:"kind"`
	Detail string `json:"detail,omitempty"`
	Reason string `json:"reason"`
}

var (
	timeType        = reflect.TypeFor[time.Time]()
	unmarshalerType = reflect.TypeFor[json.Unmarshaler]()
)

type generator struct {
	of       Declared
	valid    Template
	answered Answer
	variants []Variant
	unmade   []Unmade
}

// Generate answers the requests of each of DeclaredKinds that the declaration and the valid request
// give, in the order they are sent, and each kind they give none of, with the reason. answered is what
// the route answered the valid request.
func Generate(of Declared, valid Template, answered Answer) ([]Variant, []Unmade) {
	g := &generator{of: of, valid: valid, answered: answered}
	g.query()
	g.path()
	g.body()
	g.keys()
	g.headers()
	g.stale()
	g.undecoded()
	g.twoRefusals()
	g.otherWriter()
	g.longText()
	g.oddValues()
	return g.variants, g.unmade
}

func (g *generator) reads() bool { return g.valid.Method == http.MethodGet }

func (g *generator) add(kind Kind, detail string, make func(Template) Template) {
	g.variants = append(g.variants, Variant{Kind: kind, Detail: detail, Make: make})
}

func (g *generator) addAs(kind Kind, detail, as string, make func(Template) Template) {
	g.variants = append(g.variants, Variant{Kind: kind, Detail: detail, As: as, Make: make})
}

func (g *generator) cannot(kind Kind, detail, reason string) {
	g.unmade = append(g.unmade, Unmade{Kind: kind, Detail: detail, Reason: reason})
}

func asItIs(valid Template) Template { return valid }

func withQuery(change func(query url.Values)) func(Template) Template {
	return func(valid Template) Template {
		path, raw, _ := strings.Cut(valid.Target, "?")
		query, _ := url.ParseQuery(raw)
		change(query)
		valid.Target = path
		if encoded := query.Encode(); encoded != "" {
			valid.Target += "?" + encoded
		}
		return valid
	}
}

func setKey(name string, values ...string) func(Template) Template {
	return withQuery(func(query url.Values) { query[name] = values })
}

func dropKey(name string) func(Template) Template {
	return withQuery(func(query url.Values) { query.Del(name) })
}

var unknownKey = setKey(undeclaredName, "1")

// SessionAs is a valid request that also names a session in its query, sent as another caller: the server
// decides out of the two who asks.
func SessionAs(caller string) Variant {
	return Variant{Kind: KindSession, Detail: "as " + caller, As: caller, Make: setKey("session", generatedSession)}
}

func (g *generator) keys() {
	if !g.of.Keyed {
		why := "it takes no Idempotency-Key"
		g.cannot(KindKeyRepeated, "", why)
		g.cannot(KindKeyReused, "", why)
		g.cannot(KindKeyInvalid, "", why)
		return
	}
	other := unknownMemberAt(nil)
	if isForm(g.valid) {
		other = unknownField
	}
	g.variants = append(g.variants,
		Variant{Kind: KindKeyRepeated, Detail: "first", Make: asItIs},
		Variant{Kind: KindKeyRepeated, Detail: "again", Follows: true, Make: asItIs},
		Variant{Kind: KindKeyReused, Follows: true, Make: other},
		Variant{Kind: KindKeyInvalid, Make: withHeader(keyHeader, "one-key", "another-key")})
}

var variedHeaders = map[string]string{
	"Dispatch-Trees":  "1",
	"Dispatch-Asks":   "1",
	"Accept-Encoding": "gzip",
	"Prefer":          `return=representation; include="dispatch-recipients"`,
}

func withHeader(name string, values ...string) func(Template) Template {
	return func(valid Template) Template {
		valid.Header = valid.Header.Clone()
		if valid.Header == nil {
			valid.Header = http.Header{}
		}
		valid.Header.Del(name)
		if len(values) > 0 {
			valid.Header[http.CanonicalHeaderKey(name)] = values
		}
		return valid
	}
}

func (g *generator) headers() {
	before := len(g.variants)
	stale := `"` + strings.Repeat("0", 64) + `"`
	if tag := g.answered.Header.Get("Etag"); tag != "" && g.reads() {
		g.add(KindHeader, "If-None-Match, matching", withHeader("If-None-Match", tag))
		g.add(KindHeader, "If-None-Match, stale", withHeader("If-None-Match", stale))
	}
	if g.valid.Header.Get("If-Match") != "" {
		g.add(KindHeader, "If-Match, stale", withHeader("If-Match", stale))
		g.add(KindHeader, "If-Match, absent", withHeader("If-Match"))
	}
	for _, varies := range g.answered.Header.Values("Vary") {
		for _, name := range strings.Split(varies, ",") {
			name = http.CanonicalHeaderKey(strings.TrimSpace(name))
			if value, known := variedHeaders[name]; known {
				g.add(KindHeader, name+": "+value, withHeader(name, value))
			} else {
				g.cannot(KindHeader, name, "its answer varies on the header, and the run holds no value to send of it")
			}
		}
	}
	if kind, _, _ := mime.ParseMediaType(g.answered.Header.Get("Content-Type")); kind == "text/event-stream" {
		g.add(KindHeader, "Last-Event-ID: 1", withHeader("Last-Event-ID", "1"))
	}
	for _, name := range slices.Sorted(maps.Keys(g.of.Headers)) {
		g.add(KindHeader, name+": "+strings.Join(g.of.Headers[name], ", "), withHeader(name, g.of.Headers[name]...))
	}
	if len(g.variants) == before && !slices.ContainsFunc(g.unmade, func(u Unmade) bool { return u.Kind == KindHeader }) {
		g.cannot(KindHeader, "", "its valid request names no condition, and its answer carries no ETag and varies on no header")
	}
}

func (g *generator) stale() {
	if !slices.ContainsFunc(g.members(), func(member Member) bool { return member.Name == deleteCount }) {
		g.cannot(KindStale, "", "it declares no "+deleteCount+", so it stores no text a caller read")
		return
	}
	past := withBody(func(body map[string]any) { body[deleteCount] = json.Number("1") })
	if isForm(g.valid) {
		past = withForm(func(parts []formPart) []formPart {
			return append(parts, formField(deleteCount, "1"))
		})
	}
	g.add(KindStale, "from a caller that names no page", past)
	g.add(KindStale, "from an earlier page", func(valid Template) Template {
		return withHeader(buildHeader, "/assets/index-earlier.js")(past(valid))
	})
}

func malformedQuery(valid Template) Template {
	sign := "?"
	if strings.Contains(valid.Target, "?") {
		sign = "&"
	}
	valid.Target += sign + "zz=%zz"
	return valid
}

func refusedBody(valid Template) Template {
	valid.Body, valid.Type = []byte(refusedJSON), jsonType
	return valid
}

func (g *generator) pastEachCheck(kind Kind, refused func(Template) Template) {
	const missing = "for a project that does not exist"
	g.addAs(kind, "", CallerNone, refused)
	g.addAs(kind, "", CallerElsewhere, refused)
	noProject, named := ofNoProject(g.of, g.valid)
	if !named {
		g.cannot(kind, missing, "its valid request names no project")
		return
	}
	if kind == KindRefusedBody && noProject.Target == g.valid.Target {
		g.cannot(kind, missing, "its body alone names the project, and a refused body holds no member")
		return
	}
	g.add(kind, missing, func(valid Template) Template {
		valid, _ = ofNoProject(g.of, valid)
		return refused(valid)
	})
}

func (g *generator) undecoded() {
	if g.of.Decoded {
		g.cannot(KindMalformedQuery, "", "the shared decoder reads its query, and an unknown key is the query it refuses")
	} else {
		g.pastEachCheck(KindMalformedQuery, malformedQuery)
	}
	if g.of.Body == BodyNone {
		if g.reads() {
			g.cannot(KindRefusedBody, "", "it takes no body")
		} else {
			g.add(KindRefusedBody, "a body where it takes none", unknownMemberAt(nil))
		}
		return
	}
	g.add(KindRefusedBody, "", refusedBody)
	g.add(KindRefusedBody, "a content type that is not JSON", func(valid Template) Template {
		valid.Type = "text/plain"
		return valid
	})
	if isForm(g.valid) {
		g.add(KindRefusedBody, "a form cut short", func(valid Template) Template {
			valid.Body = valid.Body[:len(valid.Body)/2]
			return valid
		})
	}
	if !g.of.Decoded {
		g.pastEachCheck(KindRefusedBody, refusedBody)
	}
}

func (g *generator) twoRefusals() {
	const kind = KindTwoRefusals
	g.addAs(kind, "an unknown query key with another project's credential", CallerElsewhere, unknownKey)
	g.addAs(kind, "an unknown query key with a read-only token", CallerReadOnly, unknownKey)
	if g.of.Body == BodyNone {
		g.cannot(kind, "a refused body", "it takes no body")
		return
	}
	if g.of.Keyed {
		g.add(kind, "a refused body with an Idempotency-Key", refusedBody)
		g.variants = append(g.variants, Variant{Kind: kind, Detail: "the valid body under the key a refused body named", Follows: true, Make: asItIs})
	} else {
		g.cannot(kind, "a refused body with an Idempotency-Key", "it takes no Idempotency-Key")
	}
	g.addAs(kind, "a refused body with another project's credential", CallerElsewhere, refusedBody)
	named := PathNames(g.of.Pattern)
	for _, name := range named {
		missing := atNoRecord(g.of.Pattern, name)
		g.add(kind, "a refused body for a missing {"+name+"}", func(valid Template) Template { return refusedBody(missing(valid)) })
	}
	if len(named) == 0 {
		g.cannot(kind, "a refused body for a missing record", "its path names no record")
	}
	g.addAs(kind, "a refused body with another session's token", CallerOtherSession, refusedBody)
	g.addAs(kind, "a refused body from a caller who may not see what the path names", CallerOutsider, refusedBody)
}

func (g *generator) otherWriter() {
	if isForm(g.valid) || !slices.ContainsFunc(g.members(), func(member Member) bool { return member.Name == "actor" }) {
		g.cannot(KindOtherWriter, "", "it declares no actor in a JSON body")
		return
	}
	named := func(kind, id string) func(Template) Template {
		return withBody(func(body map[string]any) { body["actor"] = map[string]any{"kind": kind, "id": id} })
	}
	g.addAs(KindOtherWriter, "another session", CallerSession, named("session", generatedSession))
	g.addAs(KindOtherWriter, "a person", CallerSession, named("user", "alice"))
}
