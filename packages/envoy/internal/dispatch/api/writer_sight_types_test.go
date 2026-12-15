package api

import (
	"fmt"
	"go/token"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

// sightNamed are the field names and JSON keys that say a string field may hold what the writer
// pass hides, each with what it says: a session or a writer, and a person's login.
var sightNamed = []struct {
	pattern *regexp.Regexp
	says    string
}{
	{regexp.MustCompile(`(?i)session|actor|writer`), "a session or a writer"},
	{regexp.MustCompile(`(?i)login|assignee|person|email|asked_of|owner`), "a person"},
}

// TestEverySessionStringOfAnAnswerIsTagged walks the Go type of every body the route table says a
// route writes - each route's success answer, its other answers, the advice beside each and its
// refusals richer than errorBody - through pointers, slices, arrays, maps, struct fields and
// embedded structs, and fails on each field the writer pass (writer_sight.go) would answer
// unjudged or misread:
//
//   - (a) a string, *string or []string field whose Go name or JSON key says session, actor or
//     writer, or says login, assignee, person, email, asked_of or owner, and that carries no
//     `sight` tag: `sight:"session"` where it holds a session's id, which the pass blanks for a
//     caller who does not see that session, `sight:"session:<Field>"` where it holds one only
//     while its sibling string field <Field> holds "session", `sight:"target"` where it holds a
//     route target, which names a session as "session:<id>", `sight:"person"` where it holds a
//     person's login, which the pass blanks for a restricted reader who does not see that person
//     (access.PersonClause), and `sight:"-"` where it holds none of them;
//   - (b) an embedded pointer to an unexported struct type that holds a model.Actor or a session
//     tagged field, which the pass does not follow;
//   - (c) a `sight` tag of any other value, on a field that holds no string and is no map keyed by
//     one, or naming a sibling the struct holds no string field of.
//
// Each fault names the route the walk first reached it from and the field's path there.
func TestEverySessionStringOfAnAnswerIsTagged(t *testing.T) {
	t.Parallel()
	walk := sightTypeWalk{walked: map[reflect.Type]bool{}, holds: map[reflect.Type]bool{}}
	for _, route := range (&server{}).routes() {
		for _, body := range answerBodies(route.shape()) {
			if body != nil {
				typ := reflect.TypeOf(body)
				walk.walk(typ, route.Method+" "+route.Pattern+": "+typ.String())
			}
		}
	}
	// The walk is held to one answer it must reach and one field it must judge there: a recorded
	// result names the session that recorded it.
	if checkResult := reflect.TypeFor[displaymodel.CheckResult](); !walk.walked[checkResult] {
		t.Fatalf("the walk of %d answer types never reached %s, which the results routes answer", len(walk.walked), checkResult)
	}
	slices.Sort(walk.faults)
	for _, fault := range walk.faults {
		t.Error(fault)
	}
}

// answerBodies is every body shape says its route can write: the success answer, each other
// answer, the advice beside each, and each refusal richer than errorBody, nil where it names none.
func answerBodies(shape routeShape) []any {
	bodies := append([]any{shape.Response, shape.Advice}, shape.OtherAdvice...)
	for _, answer := range slices.Concat(shape.Also, shape.Refusals) {
		bodies = append(append(bodies, answer.Body, answer.Advice), answer.OtherAdvice...)
	}
	return bodies
}

// sightTypeWalk is one walk of the answer types: each struct type walked, once, whether each
// struct type holds a writer (holdsWriter), and the faults found.
type sightTypeWalk struct {
	walked map[reflect.Type]bool
	holds  map[reflect.Type]bool
	faults []string
}

// walk judges typ, reached at path, and every type its answer can hold. The pass blanks a
// model.Actor whole (actorType), so the walk judges none of its fields, and it reads an
// interface's value at its runtime type, which no walk of types reaches.
func (w *sightTypeWalk) walk(typ reflect.Type, path string) {
	switch typ.Kind() {
	case reflect.Pointer:
		w.walk(typ.Elem(), path)
	case reflect.Slice, reflect.Array:
		w.walk(typ.Elem(), path+"[]")
	case reflect.Map:
		w.walk(typ.Elem(), path+"{}")
	case reflect.Struct:
		if typ == actorType || w.walked[typ] {
			return
		}
		w.walked[typ] = true
		for index := range typ.NumField() {
			field := typ.Field(index)
			key, written := answerKey(field)
			if !written {
				continue
			}
			at := path + "." + field.Name
			tag, tagged := field.Tag.Lookup("sight")
			for _, named := range sightNamed {
				if !tagged && holdsString(field.Type) && (named.pattern.MatchString(field.Name) || named.pattern.MatchString(key)) {
					w.faults = append(w.faults, fmt.Sprintf("%s (%s.%s, json %q): a string named for %s carries no sight tag",
						at, typ, field.Name, key, named.says))
				}
			}
			if problem := sightTagProblem(typ, field, tag); tagged && problem != "" {
				w.faults = append(w.faults, fmt.Sprintf("%s (%s.%s): its tag sight:%q %s", at, typ, field.Name, tag, problem))
			}
			if field.Anonymous && field.Type.Kind() == reflect.Pointer && field.Type.Elem().Kind() == reflect.Struct &&
				!token.IsExported(field.Type.Elem().Name()) && w.holdsWriter(field.Type.Elem()) {
				w.faults = append(w.faults, fmt.Sprintf("%s (%s.%s): an embedded pointer to the unexported %s holds a writer the pass does not follow",
					at, typ, field.Name, field.Type.Elem()))
			}
			w.walk(field.Type, at)
		}
	}
}

// holdsWriter is whether an answer of typ can hold a model.Actor or a session tagged field.
func (w *sightTypeWalk) holdsWriter(typ reflect.Type) bool {
	switch typ.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Array, reflect.Map:
		return w.holdsWriter(typ.Elem())
	case reflect.Struct:
		if typ == actorType {
			return true
		}
		if held, known := w.holds[typ]; known {
			return held
		}
		// A type that holds itself holds no writer through that cycle that its other fields do not.
		w.holds[typ] = false
		for index := range typ.NumField() {
			field := typ.Field(index)
			if _, written := answerKey(field); !written {
				continue
			}
			if sessionTag(field.Tag.Get("sight")) || w.holdsWriter(field.Type) {
				w.holds[typ] = true
				return true
			}
		}
	}
	return false
}

// answerKey is the JSON key field is written under, and false for a field no answer writes: one
// tagged `json:"-"`, and an unexported field that is not embedded. An embedded field written
// under no key of its own answers its fields in its place, and is named here by its type.
func answerKey(field reflect.StructField) (string, bool) {
	if !field.IsExported() && !field.Anonymous {
		return "", false
	}
	tag := field.Tag.Get("json")
	if tag == "-" {
		return "", false
	}
	if name, _, _ := strings.Cut(tag, ","); name != "" {
		return name, true
	}
	return field.Name, true
}

// holdsString is whether a field of typ holds text the pass can blank: a string, a pointer to
// one or a slice of them, a named string type among them.
func holdsString(typ reflect.Type) bool {
	switch typ.Kind() {
	case reflect.String:
		return true
	case reflect.Pointer, reflect.Slice:
		return typ.Elem().Kind() == reflect.String
	}
	return false
}

// sessionTag is whether a sight tag says its field can hold what the pass hides: a session's id
// (`session`, `session:<Field>`, `target`) or a person's login (`person`).
func sessionTag(tag string) bool {
	return tag == "session" || tag == "target" || tag == "person" || strings.HasPrefix(tag, "session:")
}

// sightTagProblem is what is wrong with the sight tag tag of typ's field, "" for a tag the pass
// reads: `-` on any field, and `session`, `session:<Field>`, `target` or `person` on a field that
// holds text or is a map keyed by text, `session:<Field>` naming a string field of typ itself.
func sightTagProblem(typ reflect.Type, field reflect.StructField, tag string) string {
	if tag == "-" {
		return ""
	}
	if !sessionTag(tag) {
		return `is none of "-", "session", "session:<Field>", "target" and "person"`
	}
	if !holdsString(field.Type) && (field.Type.Kind() != reflect.Map || field.Type.Key().Kind() != reflect.String) {
		return "is on a field that holds no string and is no map keyed by one"
	}
	sibling, named := strings.CutPrefix(tag, "session:")
	if !named {
		return ""
	}
	if kind, found := typ.FieldByName(sibling); !found || kind.Type.Kind() != reflect.String || len(kind.Index) != 1 {
		return fmt.Sprintf("names %q, which is no string field of %s", sibling, typ)
	}
	return ""
}
