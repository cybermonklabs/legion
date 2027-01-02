// Package generate makes the requests that the side-by-side run's recorder sends out of a route's
// declaration and its valid request, and holds what else the recorder needs: the names of the ids a
// request names, and the log of a world's servers, which each side's server keeps too. It stands apart
// from package sidebyside so that a change here rebuilds the route tests, and neither the command nor the
// shared test fixtures.
package generate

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

	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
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
)

// Template is a route's valid request, of which a generated request changes one place.
type Template struct {
	Method, Target string
	Form           *sidebyside.PathForm
	Header         http.Header
	Type           string
	Body           []byte
	Pad            *sidebyside.Pad
}

// Variant is one generated request: Make changes the route's valid request into it.
type Variant struct {
	Kind    sidebyside.Kind
	Detail  string
	As      string
	Follows bool
	Make    func(Template) Template
}

var (
	timeType        = reflect.TypeFor[time.Time]()
	unmarshalerType = reflect.TypeFor[json.Unmarshaler]()
)

type generator struct {
	of       Declared
	valid    Template
	answered sidebyside.Answer
	variants []Variant
	unmade   []sidebyside.Unmade
}

// Variants answers the requests of each of sidebyside.DeclaredKinds that the declaration and the valid
// request give, in the order they are sent, and each kind they give none of, with the reason. answered
// is what the route answered the valid request.
func Variants(of Declared, valid Template, answered sidebyside.Answer) ([]Variant, []sidebyside.Unmade) {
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

func (g *generator) add(kind sidebyside.Kind, detail string, make func(Template) Template) {
	g.variants = append(g.variants, Variant{Kind: kind, Detail: detail, Make: make})
}

func (g *generator) addAs(kind sidebyside.Kind, detail, as string, make func(Template) Template) {
	g.variants = append(g.variants, Variant{Kind: kind, Detail: detail, As: as, Make: make})
}

func (g *generator) cannot(kind sidebyside.Kind, detail, reason string) {
	g.unmade = append(g.unmade, sidebyside.Unmade{Kind: kind, Detail: detail, Reason: reason})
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
	return Variant{Kind: sidebyside.KindSession, Detail: "as " + caller, As: caller, Make: setKey("session", generatedSession)}
}

func (g *generator) keys() {
	if !g.of.Keyed {
		why := "it takes no Idempotency-Key"
		g.cannot(sidebyside.KindKeyRepeated, "", why)
		g.cannot(sidebyside.KindKeyReused, "", why)
		g.cannot(sidebyside.KindKeyInvalid, "", why)
		return
	}
	other := unknownMemberAt(nil)
	if isForm(g.valid) {
		other = unknownField
	}
	g.variants = append(g.variants,
		Variant{Kind: sidebyside.KindKeyRepeated, Detail: "first", Make: asItIs},
		Variant{Kind: sidebyside.KindKeyRepeated, Detail: "again", Follows: true, Make: asItIs},
		Variant{Kind: sidebyside.KindKeyReused, Follows: true, Make: other},
		Variant{Kind: sidebyside.KindKeyInvalid, Make: withHeader(keyHeader, "one-key", "another-key")})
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
		const matching = "If-None-Match, matching"
		if g.of.NoMatchReason == "" {
			g.add(sidebyside.KindHeader, matching, withHeader("If-None-Match", tag))
		} else {
			g.cannot(sidebyside.KindHeader, matching, g.of.NoMatchReason)
		}
		g.add(sidebyside.KindHeader, "If-None-Match, stale", withHeader("If-None-Match", stale))
	}
	if g.valid.Header.Get("If-Match") != "" {
		g.add(sidebyside.KindHeader, "If-Match, stale", withHeader("If-Match", stale))
		g.add(sidebyside.KindHeader, "If-Match, absent", withHeader("If-Match"))
	}
	for _, varies := range g.answered.Header.Values("Vary") {
		for _, name := range strings.Split(varies, ",") {
			name = http.CanonicalHeaderKey(strings.TrimSpace(name))
			if value, known := variedHeaders[name]; known {
				g.add(sidebyside.KindHeader, name+": "+value, withHeader(name, value))
			} else {
				g.cannot(sidebyside.KindHeader, name, "its answer varies on the header, and the run holds no value to send of it")
			}
		}
	}
	if kind, _, _ := mime.ParseMediaType(g.answered.Header.Get("Content-Type")); kind == "text/event-stream" {
		g.add(sidebyside.KindHeader, "Last-Event-ID: 1", withHeader("Last-Event-ID", "1"))
	}
	for _, name := range slices.Sorted(maps.Keys(g.of.Headers)) {
		g.add(sidebyside.KindHeader, name+": "+strings.Join(g.of.Headers[name], ", "), withHeader(name, g.of.Headers[name]...))
	}
	if len(g.variants) == before && !slices.ContainsFunc(g.unmade, func(u sidebyside.Unmade) bool { return u.Kind == sidebyside.KindHeader }) {
		g.cannot(sidebyside.KindHeader, "", "its valid request names no condition, and its answer carries no ETag and varies on no header")
	}
}

func (g *generator) stale() {
	if !slices.ContainsFunc(g.members(), func(member Member) bool { return member.Name == deleteCount }) {
		g.cannot(sidebyside.KindStale, "", "it declares no "+deleteCount+", so it stores no text a caller read")
		return
	}
	past := withBody(func(body map[string]any) { body[deleteCount] = json.Number("1") })
	if isForm(g.valid) {
		past = withForm(func(parts []formPart) []formPart {
			return append(parts, formField(deleteCount, "1"))
		})
	}
	g.add(sidebyside.KindStale, "from a caller that names no page", past)
	g.add(sidebyside.KindStale, "from an earlier page", func(valid Template) Template {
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

func (g *generator) pastEachCheck(kind sidebyside.Kind, refused func(Template) Template) {
	const missing = "for a project that does not exist"
	g.addAs(kind, "", sidebyside.CallerNone, refused)
	g.addAs(kind, "", sidebyside.CallerElsewhere, refused)
	noProject, named := ofNoProject(g.of, g.valid)
	if !named {
		g.cannot(kind, missing, "its valid request names no project")
		return
	}
	if kind == sidebyside.KindRefusedBody && noProject.Target == g.valid.Target {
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
		g.cannot(sidebyside.KindMalformedQuery, "", "the shared decoder reads its query, and an unknown key is the query it refuses")
	} else {
		g.pastEachCheck(sidebyside.KindMalformedQuery, malformedQuery)
	}
	if g.of.Body == BodyNone {
		if g.reads() {
			g.cannot(sidebyside.KindRefusedBody, "", "it takes no body")
		} else {
			g.add(sidebyside.KindRefusedBody, "a body where it takes none", unknownMemberAt(nil))
		}
		return
	}
	g.add(sidebyside.KindRefusedBody, "", refusedBody)
	g.add(sidebyside.KindRefusedBody, "a content type that is not JSON", func(valid Template) Template {
		valid.Type = "text/plain"
		return valid
	})
	if isForm(g.valid) {
		g.add(sidebyside.KindRefusedBody, "a form cut short", func(valid Template) Template {
			valid.Body = valid.Body[:len(valid.Body)/2]
			return valid
		})
	}
	if !g.of.Decoded {
		g.pastEachCheck(sidebyside.KindRefusedBody, refusedBody)
	}
}

func (g *generator) twoRefusals() {
	const kind = sidebyside.KindTwoRefusals
	g.addAs(kind, "an unknown query key with another project's credential", sidebyside.CallerElsewhere, unknownKey)
	g.addAs(kind, "an unknown query key with a read-only token", sidebyside.CallerReadOnly, unknownKey)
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
	g.addAs(kind, "a refused body with another project's credential", sidebyside.CallerElsewhere, refusedBody)
	named := sidebyside.PathNames(g.of.Pattern)
	for _, name := range named {
		missing := atNoRecord(g.of.Pattern, name)
		g.add(kind, "a refused body for a missing {"+name+"}", func(valid Template) Template { return refusedBody(missing(valid)) })
	}
	if len(named) == 0 {
		g.cannot(kind, "a refused body for a missing record", "its path names no record")
	}
	g.addAs(kind, "a refused body with another session's token", sidebyside.CallerOtherSession, refusedBody)
	g.addAs(kind, "a refused body from a caller who may not see what the path names", sidebyside.CallerOutsider, refusedBody)
}

func (g *generator) otherWriter() {
	if isForm(g.valid) || !slices.ContainsFunc(g.members(), func(member Member) bool { return member.Name == "actor" }) {
		g.cannot(sidebyside.KindOtherWriter, "", "it declares no actor in a JSON body")
		return
	}
	named := func(kind, id string) func(Template) Template {
		return withBody(func(body map[string]any) { body["actor"] = map[string]any{"kind": kind, "id": id} })
	}
	g.addAs(sidebyside.KindOtherWriter, "another session", sidebyside.CallerSession, named("session", generatedSession))
	g.addAs(sidebyside.KindOtherWriter, "a person", sidebyside.CallerSession, named("user", "alice"))
}
