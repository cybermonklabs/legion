package sidebyside

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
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
	// longText is more characters than any one text's cap.
	longText = 70_000
)

// BodyKind is the form a route takes its body in.
type BodyKind int

const (
	BodyNone BodyKind = iota
	BodyJSON
	BodyForm
	BodyBytes
)

// Declared is what a route's declaration says of the requests it takes.
type Declared struct {
	Pattern string
	Query   []QueryKey
	Body    BodyKind
	// Members are the declared members of a JSON body, or the fields of a form.
	Members   *Object
	BodyLimit int64
	// Decoded is whether the shared decoder reads the declaration before the handler runs.
	Decoded bool
	// Keyed is whether the route takes an Idempotency-Key.
	Keyed       bool
	Socket      bool
	AnswersAsOf bool
	// Headers are the request headers this one route's handler reads, with a value of each: those its
	// answer's Vary does not name.
	Headers map[string][]string
	// Samples holds a value of a query key, by its name, that names something of the seed; NoItem one
	// that no item of the seed matches.
	Samples, NoItem map[string]string
	NoItemReason    string
	// OddTexts are Markdown texts that a document or an item's body refuses, by what each is.
	OddTexts map[string]string
}

// QueryKey is one key of a declared query. Type is one of string, integer, boolean, time and sort.
type QueryKey struct {
	Name     string
	Required bool
	List     bool
	Type     string
	Enum     []string
}

// Object is a declared JSON object.
type Object struct{ Members []Member }

// Member is a member of an Object: Object is what it holds, or what each of its list holds, where
// that is an object of declared members.
type Member struct {
	Name     string
	Required bool
	List     bool
	Object   *Object
	// Type is what a member that is no Object holds, or what each of its list holds: integer, boolean,
	// or string for a text and for all else.
	Type string
}

// Template is a route's valid request, of which a generated request changes one place.
type Template struct {
	Method, Target string
	Header         http.Header
	// Type is the body's content type.
	Type string
	Body []byte
	Pad  *Pad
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
	Kind   Kind
	Detail string
	// As is the caller it is sent as, or "" for the one whose valid request the route answered.
	As string
	// Follows is a request that shows something only after the one before it: it goes to the same
	// target under the same Idempotency-Key, whatever the one before it left there.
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

// QueryKeys reads the keys a declared query's fields tag: a pointer, a slice and a struct with a
// member Value each hold the key's own type, and a struct with a member Descending is a sort.
func QueryKeys(query reflect.Type) []QueryKey {
	var keys []QueryKey
	for k := range query.NumField() {
		field := query.Field(k)
		tag, tagged := field.Tag.Lookup("query")
		if !tagged {
			if field.Anonymous && field.Type.Kind() == reflect.Struct {
				keys = append(keys, QueryKeys(field.Type)...)
			}
			continue
		}
		name, _, _ := strings.Cut(tag, ",")
		key := QueryKey{Name: name, Required: field.Tag.Get("required") == "true"}
		if enum := field.Tag.Get("enum"); enum != "" {
			key.Enum = strings.Split(enum, ",")
		}
		key.Type, key.List = scalarOf(field.Type)
		keys = append(keys, key)
	}
	return keys
}

func scalarOf(typ reflect.Type) (name string, list bool) {
	switch typ.Kind() {
	case reflect.Pointer:
		return scalarOf(typ.Elem())
	case reflect.Slice:
		name, _ = scalarOf(typ.Elem())
		return name, true
	case reflect.Bool:
		return "boolean", false
	case reflect.Int, reflect.Int64:
		return "integer", false
	case reflect.Struct:
		if typ == timeType {
			return "time", false
		}
		if _, sorts := typ.FieldByName("Descending"); sorts {
			return "sort", false
		}
		if value, filters := typ.FieldByName("Value"); filters {
			return scalarOf(value.Type)
		}
	}
	return "string", false
}

// ObjectOf reads the members a type declares by its json tags, or answers nil where the type is no
// object of declared members. A type inside itself is read once.
func ObjectOf(typ reflect.Type) *Object { return objectOf(typ, nil) }

func objectOf(typ reflect.Type, within []reflect.Type) *Object {
	for typ != nil && typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	if typ == nil || typ.Kind() != reflect.Struct || typ == timeType || reflect.PointerTo(typ).Implements(unmarshalerType) || slices.Contains(within, typ) {
		return nil
	}
	within = append(slices.Clone(within), typ)
	object := &Object{}
	for k := range typ.NumField() {
		field := typ.Field(k)
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if field.Anonymous && name == "" {
			if held := objectOf(field.Type, within); held != nil {
				object.Members = append(object.Members, held.Members...)
			}
			continue
		}
		if !field.IsExported() || name == "-" {
			continue
		}
		if name == "" {
			name = field.Name
		}
		member := Member{Name: name, Required: field.Tag.Get("required") == "true"}
		of := field.Type
		for of.Kind() == reflect.Pointer {
			of = of.Elem()
		}
		if of.Kind() == reflect.Slice {
			of, member.List = of.Elem(), true
		}
		member.Object = objectOf(of, within)
		if member.Object == nil {
			member.Type, _ = scalarOf(of)
		}
		object.Members = append(object.Members, member)
	}
	return object
}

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

// withQuery changes the request's query.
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

func (g *generator) query() {
	g.add(KindSession, "", setKey("session", generatedSession))
	g.addAs(KindSession, "another session's", CallerSession, setKey("session", generatedSession))
	g.add(KindUnknownKey, "", unknownKey)
	g.add(KindUnstorable, "a NUL character", setKey("session", "\x00"))
	g.add(KindUnstorable, "text that is no UTF-8", setKey("session", "\xff"))
	_, raw, _ := strings.Cut(g.valid.Target, "?")
	held, _ := url.ParseQuery(raw)
	optional, sorts := false, false
	for _, key := range g.of.Query {
		switch {
		case key.Type == "sort":
			sorts = true
			for _, field := range key.Enum {
				g.add(KindSort, key.Name+"="+field, setKey(key.Name, field))
				g.add(KindSort, key.Name+"=-"+field, setKey(key.Name, "-"+field))
			}
			g.add(KindSort, key.Name+"=", setKey(key.Name, ""))
			continue
		case key.Required:
			continue
		}
		optional = true
		if held.Has(key.Name) {
			g.add(KindOptionalKey, key.Name+" absent", dropKey(key.Name))
		} else if key.Name != "as_of" || !g.of.AnswersAsOf {
			g.add(KindOptionalKey, key.Name+" present", setKey(key.Name, g.sample(key)))
		}
		g.add(KindOptionalKey, key.Name+" empty", setKey(key.Name, ""))
	}
	if !optional {
		g.cannot(KindOptionalKey, "", "it declares no optional query key")
	}
	if !sorts {
		g.cannot(KindSort, "", "it declares no sort")
	}
	g.repeatedKeys(held)
	g.noItem()
	switch {
	case !g.of.AnswersAsOf:
		g.cannot(KindPastTime, "", "it answers no as_of")
	default:
		g.add(KindPastTime, "", setKey("as_of", g.sample(QueryKey{Name: "as_of", Type: "time"})))
	}
}

func (g *generator) sample(key QueryKey) string {
	if len(key.Enum) > 0 {
		return key.Enum[0]
	}
	if value, held := g.of.Samples[key.Name]; held {
		return value
	}
	switch key.Type {
	case "integer":
		return "1"
	case "boolean":
		return "true"
	case "time":
		return timeSample
	}
	return missingName
}

// repeatedKeys sends twice the key every route takes, a key of one value, the valid request's own
// where it names one, and a key that takes a list.
func (g *generator) repeatedKeys(held url.Values) {
	g.add(KindRepeatedKey, "session", setKey("session", generatedSession, generatedSession))
	var one, list *QueryKey
	for k := range g.of.Query {
		key := &g.of.Query[k]
		switch {
		case key.List:
			if list == nil {
				list = key
			}
		case one == nil, held.Has(key.Name) && !held.Has(one.Name):
			one = key
		}
	}
	for _, key := range []*QueryKey{one, list} {
		if key == nil {
			continue
		}
		value := held.Get(key.Name)
		if value == "" {
			value = g.sample(*key)
		}
		g.add(KindRepeatedKey, key.Name, setKey(key.Name, value, value))
	}
}

// shapingKeys pick a page, a past time or a form of an answer, and narrow no list to some of its items.
var shapingKeys = map[string]bool{
	"limit": true, "offset": true, "after": true, "before": true, "cursor": true, "comments_before": true, "order": true, "by": true,
	"as_of": true, "version": true, "version_from": true, "version_to": true, "versions": true,
	"include": true, "exclude": true, "include_deleted": true, "view": true, "blocks": true, "download": true, "task-identities": true,
	"artifacts": true, "referenced_by_count": true, "wait": true, "branch": true,
}

func (g *generator) noItem() {
	if !g.reads() {
		g.cannot(KindNoItem, "", "a write reads no list")
		return
	}
	if g.of.NoItemReason != "" {
		g.cannot(KindNoItem, "", g.of.NoItemReason)
		return
	}
	for _, key := range g.of.Query {
		if value, held := g.of.NoItem[key.Name]; held && (len(key.Enum) == 0 || slices.Contains(key.Enum, value)) {
			g.add(KindNoItem, key.Name, setKey(key.Name, value))
			return
		}
	}
	var shaping, narrowing []string
	for _, key := range g.of.Query {
		if shapingKeys[key.Name] {
			shaping = append(shaping, key.Name)
		} else {
			narrowing = append(narrowing, key.Name)
		}
	}
	switch {
	case len(narrowing) > 0:
		g.cannot(KindNoItem, "", "a gap: the run holds no value that every item misses for "+strings.Join(narrowing, ", "))
	case len(shaping) > 0:
		g.cannot(KindNoItem, "", "none of its query keys narrows a list: "+strings.Join(shaping, ", "))
	default:
		g.cannot(KindNoItem, "", "it declares no query key but session")
	}
}

var (
	wildcard   = regexp.MustCompile(`^\{([a-z_]+)(\.\.\.)?\}$`)
	uuidShape  = regexp.MustCompile(`^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$`)
	digitShape = regexp.MustCompile(`^\d+$`)
)

// PathNames answers the names of the pattern's wildcards.
func PathNames(pattern string) []string {
	var named []string
	for _, segment := range strings.Split(pattern, "/") {
		if found := wildcard.FindStringSubmatch(segment); found != nil {
			named = append(named, found[1])
		}
	}
	return named
}

// atNoRecord names, for one wildcard of the pattern, a record no row holds, of the form of the
// one the valid request names.
func atNoRecord(pattern, name string) func(Template) Template {
	return func(valid Template) Template {
		path, query, asks := strings.Cut(valid.Target, "?")
		segments, of := strings.Split(path, "/"), strings.Split(pattern, "/")
		for at, segment := range of {
			found := wildcard.FindStringSubmatch(segment)
			if found == nil || found[1] != name || at >= len(segments) {
				continue
			}
			value, _ := url.PathUnescape(segments[at])
			segments[at] = url.PathEscape(missingValue(of[at-1], name, value))
			if found[2] != "" {
				segments = segments[:at+1]
			}
		}
		valid.Target = strings.Join(segments, "/")
		if asks {
			valid.Target += "?" + query
		}
		return valid
	}
}

func missingValue(collection, name, value string) string {
	switch {
	case name == "key" && collection == "issues":
		return missingIssue
	case name == "key" && collection == "projects":
		return missingProject
	case uuidShape.MatchString(value):
		return MissingID
	case digitShape.MatchString(value):
		return "999999"
	case name == "session_id":
		return missingSession
	case strings.Contains(value, "@"):
		return "nobody@example.com"
	}
	return missingName
}

func (g *generator) path() {
	named := PathNames(g.of.Pattern)
	for _, name := range named {
		g.add(KindMissingRecord, "{"+name+"}", atNoRecord(g.of.Pattern, name))
	}
	if len(named) == 0 {
		g.cannot(KindMissingRecord, "", "its path names no record")
	}
}

// ofNoProject names a project that does not exist where the request names one: in its path, its
// query or its body.
func ofNoProject(of Declared, valid Template) (Template, bool) {
	for _, collection := range []string{"/issues/{key}", "/projects/{key}"} {
		if strings.Contains(of.Pattern, collection) {
			return atNoRecord(of.Pattern, "key")(valid), true
		}
	}
	_, raw, _ := strings.Cut(valid.Target, "?")
	if query, err := url.ParseQuery(raw); err == nil && query.Get("project") != "" {
		return setKey("project", missingProject)(valid), true
	}
	if isForm(valid) {
		return valid, false
	}
	body, err := decodeObject(valid.Body)
	if err != nil {
		return valid, false
	}
	switch body["project"].(type) {
	case string:
		body["project"] = missingProject
	case []any:
		body["project"] = []any{missingProject}
	default:
		return valid, false
	}
	valid.Body = encode(body)
	return valid, true
}

func isForm(valid Template) bool {
	kind, _, err := mime.ParseMediaType(valid.Type)
	return err == nil && kind == "multipart/form-data"
}

// decodeObject reads a JSON object, and no body as an empty one.
func decodeObject(body []byte) (map[string]any, error) {
	if len(body) == 0 {
		return map[string]any{}, nil
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var object map[string]any
	if err := decoder.Decode(&object); err != nil {
		return nil, fmt.Errorf("the body is no JSON object: %w", err)
	}
	return object, nil
}

func encode(value any) []byte {
	var text bytes.Buffer
	encoder := json.NewEncoder(&text)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		panic("encode a decoded JSON value: " + err.Error())
	}
	return bytes.TrimSpace(text.Bytes())
}

// place is a declared object of a body: the members that lead to it, a list's first item standing for
// the list, and whether the valid request holds one there.
type place struct {
	steps  []Member
	object *Object
	held   bool
}

func (p place) pointer() string {
	var at strings.Builder
	for _, step := range p.steps {
		at.WriteString("/" + step.Name)
		if step.List {
			at.WriteString("/0")
		}
	}
	return at.String()
}

func placesOf(object *Object, value any, held bool, steps []Member) []place {
	if object == nil {
		return nil
	}
	places := []place{{steps: steps, object: object, held: held}}
	members, _ := value.(map[string]any)
	for _, member := range object.Members {
		inner := members[member.Name]
		if list, lists := inner.([]any); lists && member.List {
			inner = nil
			if len(list) > 0 {
				inner = list[0]
			}
		}
		_, isObject := inner.(map[string]any)
		places = append(places, placesOf(member.Object, inner, isObject, append(slices.Clone(steps), member))...)
	}
	return places
}

// objectAt answers the object at the place, which it makes where the body holds none.
func objectAt(body map[string]any, steps []Member) map[string]any {
	for _, step := range steps {
		if step.List {
			list, _ := body[step.Name].([]any)
			if len(list) == 0 {
				list = []any{map[string]any{}}
			}
			if _, isObject := list[0].(map[string]any); !isObject {
				list[0] = map[string]any{}
			}
			body[step.Name] = list
			body = list[0].(map[string]any)
			continue
		}
		inner, isObject := body[step.Name].(map[string]any)
		if !isObject {
			inner = map[string]any{}
			body[step.Name] = inner
		}
		body = inner
	}
	return body
}

// withBody changes a decoded copy of the request's JSON body.
func withBody(change func(body map[string]any)) func(Template) Template {
	return func(valid Template) Template {
		body, err := decodeObject(valid.Body)
		if err != nil {
			return valid
		}
		change(body)
		valid.Body, valid.Type = encode(body), jsonType
		return valid
	}
}

func unknownMemberAt(steps []Member) func(Template) Template {
	return withBody(func(body map[string]any) {
		objectAt(body, steps)[undeclaredName] = map[string]any{"deep": []any{json.Number("1")}}
	})
}

type formPart struct {
	header  map[string][]string
	name    string
	content []byte
}

// withForm changes the parts of the request's form, and keeps its boundary.
func withForm(change func(parts []formPart) []formPart) func(Template) Template {
	return func(valid Template) Template {
		_, params, err := mime.ParseMediaType(valid.Type)
		if err != nil {
			return valid
		}
		reader := multipart.NewReader(bytes.NewReader(valid.Body), params["boundary"])
		var parts []formPart
		for {
			part, err := reader.NextRawPart()
			if err != nil {
				break
			}
			content, err := io.ReadAll(part)
			if err != nil {
				return valid
			}
			parts = append(parts, formPart{header: part.Header, name: part.FormName(), content: content})
		}
		var body bytes.Buffer
		writer := multipart.NewWriter(&body)
		if err := writer.SetBoundary(params["boundary"]); err != nil {
			return valid
		}
		for _, part := range change(parts) {
			into, err := writer.CreatePart(part.header)
			if err != nil {
				return valid
			}
			if _, err := into.Write(part.content); err != nil {
				return valid
			}
		}
		if err := writer.Close(); err != nil {
			return valid
		}
		valid.Body = body.Bytes()
		return valid
	}
}

func formField(name, value string) formPart {
	return formPart{header: map[string][]string{"Content-Disposition": {`form-data; name="` + name + `"`}}, name: name, content: []byte(value)}
}

var unknownField = withForm(func(parts []formPart) []formPart {
	return append(parts, formField(undeclaredName, "1"))
})

func (g *generator) body() {
	noBody := ""
	switch g.of.Body {
	case BodyNone:
		noBody = "it takes no body"
	case BodyBytes:
		noBody = "its body is bytes, of which it declares no member"
	}
	g.requiredKeys()
	switch {
	case noBody != "":
		g.cannot(KindUnknownMember, "", noBody)
		if g.of.Body == BodyBytes || !g.reads() {
			g.add(KindPastLimit, "", g.pastLimit())
		} else {
			g.cannot(KindPastLimit, "", noBody)
		}
	case isForm(g.valid):
		g.add(KindUnknownMember, "/", unknownField)
		for _, field := range g.members() {
			if field.Required {
				g.add(KindMissingMember, "/"+field.Name, withForm(func(parts []formPart) []formPart {
					return slices.DeleteFunc(parts, func(part formPart) bool { return part.name == field.Name })
				}))
			}
		}
		g.add(KindPastLimit, "", g.pastLimit())
	default:
		g.jsonBody()
	}
	if !slices.ContainsFunc(g.variants, func(v Variant) bool { return v.Kind == KindMissingMember }) {
		g.cannot(KindMissingMember, "", "it declares no required member or query key that the valid request holds")
	}
}

func (g *generator) members() []Member {
	if g.of.Members == nil {
		return nil
	}
	return g.of.Members.Members
}

func (g *generator) requiredKeys() {
	for _, key := range g.of.Query {
		if key.Required {
			g.add(KindMissingMember, "?"+key.Name, dropKey(key.Name))
		}
	}
}

func (g *generator) jsonBody() {
	body, err := decodeObject(g.valid.Body)
	if err != nil {
		g.cannot(KindUnknownMember, "", "its valid body is no JSON object")
		g.cannot(KindPastLimit, "", "its valid body is no JSON object")
		return
	}
	places := placesOf(g.of.Members, body, true, nil)
	if len(places) == 0 {
		places = []place{{held: true}}
	}
	for _, at := range places {
		detail := at.pointer()
		if detail == "" {
			detail = "/"
		}
		g.add(KindUnknownMember, detail, unknownMemberAt(at.steps))
		if at.object == nil || !at.held {
			continue
		}
		object := objectAt(body, at.steps)
		for _, member := range at.object.Members {
			if _, sent := object[member.Name]; member.Required && sent {
				g.add(KindMissingMember, at.pointer()+"/"+member.Name, withBody(func(body map[string]any) {
					delete(objectAt(body, at.steps), member.Name)
				}))
			}
		}
	}
	g.add(KindPastLimit, "", g.pastLimit())
}

// pastLimit pads the body past its limit: spaces inside a JSON body's object, more of an upload's
// file, more bytes of any other.
func (g *generator) pastLimit() func(Template) Template {
	return func(valid Template) Template {
		pad := &Pad{Count: g.of.BodyLimit, Filler: " "}
		switch {
		case isForm(valid):
			pad.Filler = "a"
			at := max(bytes.Index(valid.Body, []byte(`filename="`)), 0)
			if end := bytes.Index(valid.Body[at:], []byte("\r\n\r\n")); end >= 0 {
				pad.At = at + end + len("\r\n\r\n")
			}
		case g.of.Body == BodyBytes:
			pad.Filler = "a"
		default:
			if len(valid.Body) == 0 {
				valid.Body, valid.Type = []byte("{}"), jsonType
			}
			pad.At = bytes.IndexByte(valid.Body, '{') + 1
		}
		pad.Count++
		valid.Pad = pad
		return valid
	}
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

// variedHeaders are the request headers an answer names in Vary, each with the value the run sends.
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

// stale names a count of deletes that no document of the seed has: a server tells a page whose build
// knows no such count apart from every other caller.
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

// pastEachCheck sends a request the handler itself refuses with no credential, with one of another
// project, and for a project that does not exist: each check that refuses those stands before the
// handler of a row the shared decoder does not read.
func (g *generator) pastEachCheck(kind Kind, refused func(Template) Template) {
	const missing = "for a project that does not exist"
	g.addAs(kind, "", CallerNone, refused)
	g.addAs(kind, "", CallerElsewhere, refused)
	if _, named := ofNoProject(g.of, g.valid); !named {
		g.cannot(kind, missing, "its valid request names no project")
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

// longestText is where the valid body holds its longest text of several words, in the body or in a
// declared object of it, or else its longest text at the top level.
func (g *generator) longestText() (at []Member, name string, found bool) {
	body, err := decodeObject(g.valid.Body)
	if err != nil || g.of.Body == BodyNone || isForm(g.valid) {
		return nil, "", false
	}
	places := placesOf(g.of.Members, body, true, nil)
	if len(places) == 0 {
		places = []place{{held: true}}
	}
	longest, words := "", false
	for _, held := range places {
		if !held.held {
			continue
		}
		object := objectAt(body, held.steps)
		for _, member := range slices.Sorted(maps.Keys(object)) {
			text, isText := object[member].(string)
			several := strings.Contains(strings.TrimSpace(text), " ")
			if !isText || text == "" || !several && (words || len(held.steps) > 0) {
				continue
			}
			if several && !words || len(text) > len(longest) {
				at, name, longest, words = held.steps, member, text, several
			}
		}
	}
	return at, name, name != ""
}

// longText makes the body's longest text longer than any text's cap.
func (g *generator) longText() {
	steps, name, found := g.longestText()
	if !found {
		g.cannot(KindLongText, "", "its valid body holds no text")
		return
	}
	g.add(KindLongText, place{steps: steps}.pointer()+"/"+name, func(valid Template) Template {
		body, err := decodeObject(valid.Body)
		if err != nil {
			return valid
		}
		const end = "\u0001"
		object := objectAt(body, steps)
		text, _ := object[name].(string)
		object[name] = text + end
		marked, escaped := encode(body), encode(end)
		escaped = escaped[1 : len(escaped)-1]
		at := bytes.LastIndex(marked, escaped)
		valid.Body, valid.Type = slices.Concat(marked[:at], marked[at+len(escaped):]), jsonType
		valid.Pad = &Pad{At: at, Count: longText / int64(len(" word")), Filler: " word"}
		return valid
	})
}

// oddValues gives each member of the valid body's declared objects a value of its type that few rules
// admit: a text a blank one and one of two words, as no key, id, date or listed name is; a number -1; a
// list one such item; an object no member. A union's body also holds a member that names its arm, which
// the arm does not declare. The body's longest text is each of OddTexts in turn.
func (g *generator) oddValues() {
	const why = "it declares no member of a JSON body"
	body, err := decodeObject(g.valid.Body)
	if err != nil || g.of.Body == BodyNone || isForm(g.valid) || len(g.members()) == 0 {
		g.cannot(KindOddValue, "", why)
		return
	}
	for _, at := range placesOf(g.of.Members, body, true, nil) {
		if !at.held {
			continue
		}
		for _, member := range at.object.Members {
			for _, odd := range oddOf(member) {
				g.oddValue(at.steps, member.Name, string(encode(odd)), odd)
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(body)) {
		if _, isText := body[name].(string); isText && !slices.ContainsFunc(g.members(), func(member Member) bool { return member.Name == name }) {
			for _, odd := range oddOf(Member{Name: name}) {
				g.oddValue(nil, name, string(encode(odd)), odd)
			}
		}
	}
	if steps, name, found := g.longestText(); found {
		for _, said := range slices.Sorted(maps.Keys(g.of.OddTexts)) {
			g.oddValue(steps, name, "("+said+")", g.of.OddTexts[said])
		}
	}
}

func (g *generator) oddValue(steps []Member, name, said string, odd any) {
	g.add(KindOddValue, place{steps: steps}.pointer()+"/"+name+" "+said, withBody(func(body map[string]any) {
		objectAt(body, steps)[name] = odd
	}))
}

func oddOf(member Member) []any {
	var odd []any
	switch {
	case member.Object != nil:
		odd = []any{map[string]any{}}
	case member.Type == "integer":
		odd = []any{json.Number("-1")}
	case member.Type == "boolean":
		return nil
	case member.List:
		odd = []any{"zz none"}
	default:
		return []any{" ", "zz none"}
	}
	if member.List {
		return []any{odd}
	}
	return odd
}
