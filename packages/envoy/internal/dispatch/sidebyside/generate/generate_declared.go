package generate

import (
	"reflect"
	"slices"
	"strings"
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
	Pattern         string
	Query           []QueryKey
	Body            BodyKind
	Members         *Object
	BodyLimit       int64
	Decoded         bool
	Keyed           bool
	Socket          bool
	Session         bool
	AnswersAsOf     bool
	Headers         map[string][]string
	Samples, NoItem map[string]string
	NoItemReason    string
	NoMatchReason   string
	OddTexts        map[string]string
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
	Type     string
}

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
