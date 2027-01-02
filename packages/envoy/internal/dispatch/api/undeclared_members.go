package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/swaggest/jsonschema-go"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/sightkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func (s *server) refuseUndeclaredMembers(route core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
	refusalIsKept := route.Body.Kind == routing.BodyUpload || !route.Decoded()
	return func(w http.ResponseWriter, r *http.Request) {
		if !sightkit.PrefersStrictReading(r) {
			next(w, r)
			return
		}
		undeclared, read := undeclaredMembersOf(route, r)
		if !read {
			next(w, r)
			return
		}
		sightkit.ApplyPreference(w.Header(), routing.StrictReadingPreference)
		if len(undeclared) == 0 {
			next(w, r)
			return
		}
		if !refusalIsKept {
			core.DropKeyedAnswer(r.Context())
		}
		core.WriteBody(w, r, apicode.InvalidInput, 0, func(name string) any {
			return routing.UndeclaredMembersBody{Code: name, Undeclared: undeclared,
				Error: "this route does not declare " + strings.Join(undeclared, ", ") + ", and nothing was written"}
		})
	}
}

func undeclaredMembersOf(route core.ApiRoute, r *http.Request) (undeclared []string, read bool) {
	decoded, _ := core.DecodedV2(r)
	switch {
	case decoded != nil && decoded.Form != nil:
		undeclared = undeclaredInForm(reflect.TypeOf(route.Body.Type), decoded.Form)
		undeclared = append(undeclared, decoded.UndeclaredParts...)
	case decoded != nil && decoded.BodyRead:
		undeclared = undeclaredInBody(r, route, reflect.TypeOf(decoded.Body), decoded.Raw)
	case route.Body.Kind == routing.BodyBytes:
	default:
		sent, whole := peekBody(r, route.BodyLimit.Bytes)
		typ := reflect.TypeOf(route.Body.Type)
		if !whole || len(sent) > 0 && !holdsObject(r, typ, sent) {
			return nil, false
		}
		undeclared = undeclaredInBody(r, route, typ, sent)
	}
	return withoutRepeats(undeclared), true
}

func peekBody(r *http.Request, limit int64) (sent []byte, whole bool) {
	if r.Body == nil {
		return nil, true
	}
	rest := r.Body
	sent, err := io.ReadAll(io.LimitReader(rest, limit))
	if len(sent) > 0 {
		r.Body = struct {
			io.Reader
			io.Closer
		}{io.MultiReader(bytes.NewReader(sent), rest), rest}
	}
	return sent, err == nil && int64(len(sent)) < limit
}

func holdsObject(r *http.Request, typ reflect.Type, sent []byte) bool {
	if typ == nil {
		_, err := core.BodyMembers(sent)
		return err == nil
	}
	return core.JsonContentTypeRefusal(r) == nil && json.Unmarshal(sent, reflect.New(typ).Interface()) == nil
}

func undeclaredInForm(typ reflect.Type, form map[string][]string) []string {
	names := inAnyCase
	var undeclared []string
	declared := declaredMembers(typ)
	for _, name := range slices.Sorted(maps.Keys(declared)) {
		if given := form[name]; len(given) == 1 {
			undeclared = append(undeclared, names.undeclaredIn(name, declared[name], json.RawMessage(given[0]))...)
		}
	}
	return undeclared
}

func undeclaredInBody(r *http.Request, route core.ApiRoute, typ reflect.Type, sent []byte) []string {
	names := inAnyCase
	if route.HumaReads {
		names = asDeclared
	}
	if typ != nil && typ.Kind() != reflect.Struct {
		return names.undeclaredIn("", typ, sent)
	}
	declared := map[string]reflect.Type{}
	if typ != nil {
		declared = declaredMembers(typ)
	}
	var also []string
	if served, switched := r.Context().Value(servedSwitchKey{}).(*routeSwitch); switched {
		also = served.membersOfCases()
	}
	switch {
	case route.Body.Kind == routing.BodyStateUnion:
		also = append(also, "state")
	case route.Body.Kind == routing.BodyKindUnion && !routing.PatternNames(route.Pattern, "kind"):
		also = append(also, "kind")
	}
	for _, name := range also {
		if _, held := declared[name]; !held {
			declared[name] = nil
		}
	}
	return names.undeclaredBeside("", declared, sent)
}

// memberNames is how the reader of a body takes the name of a member: the server's decoder in any case, and
// Huma as it is declared.
type memberNames int

const (
	inAnyCase memberNames = iota
	asDeclared
)

func (names memberNames) undeclaredIn(path string, typ reflect.Type, sent json.RawMessage) []string {
	for typ != nil && typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	if typ == nil || statesItsOwnSchema(typ) {
		return nil
	}
	var undeclared []string
	switch typ.Kind() {
	case reflect.Struct:
		declared := declaredMembers(typ)
		if union, named := itemUnions[typ]; named {
			arm := armOfItem(union, sent)
			if arm == nil {
				return nil
			}
			maps.Copy(declared, declaredMembers(arm))
		}
		return names.undeclaredBeside(path, declared, sent)
	case reflect.Map:
		members, _ := core.BodyMembers(sent)
		for _, member := range members {
			undeclared = append(undeclared, names.undeclaredIn(memberPath(path, member.Name), typ.Elem(), member.Value)...)
		}
	case reflect.Slice, reflect.Array:
		var items []json.RawMessage
		if typ.Elem().Kind() == reflect.Uint8 || json.Unmarshal(sent, &items) != nil {
			return nil
		}
		for index, item := range items {
			undeclared = append(undeclared, names.undeclaredIn(fmt.Sprintf("%s[%d]", path, index), typ.Elem(), item)...)
		}
	}
	return undeclared
}

func (names memberNames) undeclaredBeside(path string, declared map[string]reflect.Type, sent []byte) []string {
	var undeclared []string
	members, _ := core.BodyMembers(sent)
	for _, member := range members {
		if typ, held := names.memberNamed(declared, member.Name); held {
			undeclared = append(undeclared, names.undeclaredIn(memberPath(path, member.Name), typ, member.Value)...)
		} else {
			undeclared = append(undeclared, memberPath(path, member.Name))
		}
	}
	return undeclared
}

func (names memberNames) memberNamed(declared map[string]reflect.Type, name string) (reflect.Type, bool) {
	if typ, held := declared[name]; held {
		return typ, true
	}
	for stated, typ := range declared {
		if names == inAnyCase && strings.EqualFold(stated, name) {
			return typ, true
		}
	}
	return nil, false
}

func memberPath(path, name string) string {
	if path == "" {
		return name
	}
	return path + "." + name
}

func declaredMembers(typ reflect.Type) map[string]reflect.Type {
	declared := map[string]reflect.Type{}
	for key, field := range openAPIObjectFields(typ) {
		stated := field.Type
		if row, named := rawFieldSchemas[key]; named && row.GoType != nil {
			stated = reflect.TypeOf(row.GoType)
			if row.MapValues {
				stated = reflect.MapOf(reflect.TypeFor[string](), stated)
			}
		}
		if held, twice := declared[key.Field]; twice && held != stated {
			stated = nil
		}
		declared[key.Field] = stated
	}
	return declared
}

func statesItsOwnSchema(typ reflect.Type) bool {
	typ = reflect.PointerTo(typ)
	return typ.Implements(reflect.TypeFor[jsonschema.RawExposer]()) || typ.Implements(reflect.TypeFor[huma.SchemaProvider]())
}

func armOfItem(union itemUnion, sent []byte) reflect.Type {
	members, _ := core.BodyMembers(sent)
	var arm string
	for _, member := range members {
		if strings.EqualFold(member.Name, union.Key) && json.Unmarshal(member.Value, &arm) != nil {
			return nil
		}
	}
	return union.Arms[arm]
}

func withoutRepeats(names []string) []string {
	seen := map[string]bool{}
	return slices.DeleteFunc(names, func(name string) bool {
		repeated := seen[name]
		seen[name] = true
		return repeated
	})
}
