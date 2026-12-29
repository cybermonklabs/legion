package routing

import (
	"cmp"
	"encoding"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/danielgtaylor/huma/v2"
)

// SchemaSets holds the types that FinishSchemas reads for one version, as the old emitter derives
// them from the routes it sees.
type SchemaSets struct {
	// Requests holds each type that a request body reaches: its object stays open in /api/v2.
	Requests []reflect.Type
	// RequestOnly holds each type of Requests that no answer reaches: it requires only the members
	// tagged required:"true".
	RequestOnly []reflect.Type
	// Recipients holds each answer type whose object gains the optional write_recipients member.
	Recipients []reflect.Type
	// WriteRecipients is the type of the write_recipients member.
	WriteRecipients reflect.Type
}

type proxied struct {
	of   reflect.Type
	name string
}

// proxies is keyed by proxy type: a proxy has one name in every registry, and Huma gives the namer
// the proxy, never the type it stands for.
var proxies sync.Map

// NewRegistry returns Huma's map registry, the one type into which Huma copies its configuration's
// schema settings, with a namer that names each type as the old emitter does: its own name method,
// then overrides, then the name its proxy was registered under, then SchemaName.
func NewRegistry(overrides map[reflect.Type]string) huma.Registry {
	owners := map[string]reflect.Type{}
	registry := huma.NewMapRegistry(SchemaPrefix, func(t reflect.Type, hint string) string {
		for t.Kind() == reflect.Pointer {
			t = t.Elem()
		}
		name := typeName(t, overrides)
		if name == "" && t.Kind() == reflect.Struct {
			// Huma finds a type that it has seen by this name alone, so a name made from the member's,
			// which two of these can share, gives the one's schema for the other.
			return t.String()
		}
		if name == "" {
			return huma.DefaultSchemaNamer(t, hint)
		}
		if !getsReference(t) {
			return name
		}
		switch owner, taken := owners[name]; {
		case !taken:
			owners[name] = t
		case owner != t:
			panic(fmt.Sprintf("schema name %s is wanted by both %s and %s: name one of them in the overrides",
				name, GoTypeName(owner), GoTypeName(t)))
		}
		return name
	})
	registry.RegisterTypeAlias(reflect.TypeFor[int](), reflect.TypeFor[plainInt]())
	for _, unsigned := range []reflect.Type{
		reflect.TypeFor[uint](), reflect.TypeFor[uint8](), reflect.TypeFor[uint16](), reflect.TypeFor[uint32](), reflect.TypeFor[uint64](),
	} {
		registry.RegisterTypeAlias(unsigned, reflect.TypeFor[plainUint]())
	}
	return registry
}

// plainInt and plainUint stand for int and for each unsigned type, to which Huma gives a format and
// today's document gives none.
type (
	plainInt  int
	plainUint uint
)

func (plainInt) Schema(huma.Registry) *huma.Schema { return &huma.Schema{Type: huma.TypeInteger} }

func (plainUint) Schema(huma.Registry) *huma.Schema {
	return &huma.Schema{Type: huma.TypeInteger, Minimum: schemaBound(0)}
}

func typeName(t reflect.Type, overrides map[reflect.Type]string) string {
	if name, named := NameMethod(t); named {
		return name
	}
	if name, overridden := overrides[t]; overridden {
		return name
	}
	if proxy, ok := proxies.Load(t); ok {
		return proxy.(proxied).name
	}
	return SchemaName(t)
}

// getsReference reports whether Huma's map registry gives the named type t a component of its own
// (registry.go:99-117); only such a type can clash with another under one name.
func getsReference(t reflect.Type) bool {
	if t.Kind() != reflect.Struct || t == reflect.TypeFor[time.Time]() {
		return false
	}
	for _, each := range []reflect.Type{t, reflect.PointerTo(t)} {
		if each.Implements(reflect.TypeFor[huma.SchemaProvider]()) || each.Implements(reflect.TypeFor[encoding.TextUnmarshaler]()) {
			return false
		}
	}
	return t.Name() != ""
}

// Alias makes r read proxy in place of t, and names proxy's schema name.
func Alias(r huma.Registry, t, proxy reflect.Type, name string) {
	if held, loaded := proxies.LoadOrStore(proxy, proxied{of: t, name: name}); loaded && held != (proxied{of: t, name: name}) {
		panic(fmt.Sprintf("proxy %s stands for %s as %s, not for %s as %s",
			GoTypeName(proxy), GoTypeName(held.(proxied).of), held.(proxied).name, GoTypeName(t), name))
	}
	r.RegisterTypeAlias(t, proxy)
}

// FinishSchemas is the pass after the build: it gives each request body's object today's required
// members, closes each other object in /api/v2 and none in /api/v1, gives each member what only its Go
// field says (followFields), lists null in each enum that can be null and gives bytes their format
// (finishValues), states each struct that has no name where another component holds it (InPlace), and
// adds the optional write_recipients member to each answer object of sets.
func FinishSchemas(r huma.Registry, version int, sets SchemaSets) {
	requests, requestOnly := typeSet(sets.Requests), typeSet(sets.RequestOnly)
	components := r.Map()
	for _, name := range slices.Sorted(maps.Keys(components)) {
		schema := components[name]
		finishValues(schema)
		built := r.TypeFromRef(SchemaPrefix + name)
		if built == nil || built.Kind() != reflect.Struct || schema.Type != huma.TypeObject {
			continue
		}
		of := built
		if proxy, ok := proxies.Load(built); ok {
			of = proxy.(proxied).of
		}
		followFields(schema, built)
		if requestOnly[of] {
			schema.Required = taggedRequired(built)
		}
		schema.AdditionalProperties = nil
		if version == 2 && !requests[of] {
			schema.AdditionalProperties = false
		}
		schema.PrecomputeMessages()
	}
	for name, schema := range components {
		if !IsUnnamed(name) {
			InPlace(r, schema)
		}
	}
	if len(sets.Recipients) == 0 {
		return
	}
	recipients := r.Schema(sets.WriteRecipients, true, "")
	for _, answer := range sets.Recipients {
		reference := r.Schema(answer, true, "").Ref
		schema := components[strings.TrimPrefix(reference, SchemaPrefix)]
		if reference == "" || schema == nil || schema.Properties == nil {
			panic(fmt.Sprintf("answer type %s has no object to hold write_recipients", GoTypeName(answer)))
		}
		schema.Properties["write_recipients"] = recipients
		schema.PrecomputeMessages()
	}
}

// IsUnnamed reports whether the component name is that of a struct with no name of its own, which is
// its Go text. The document states such a struct where it is held (InPlace) and holds no component of
// it.
func IsUnnamed(name string) bool { return strings.HasPrefix(name, "struct {") }

// InPlace is schema with each struct that has no name stated where schema holds it, as today's
// document does. FinishSchemas has finished r.
func InPlace(r huma.Registry, schema *huma.Schema) *huma.Schema {
	if schema == nil {
		return nil
	}
	held, nullable := schema, false
	if len(schema.AnyOf) == 2 && schema.AnyOf[1].Type == huma.TypeNull {
		held, nullable = schema.AnyOf[0], true
	}
	if name, refers := strings.CutPrefix(held.Ref, SchemaPrefix); refers && IsUnnamed(name) {
		stated := *InPlace(r, r.Map()[name])
		stated.Nullable = stated.Nullable || nullable
		stated.Description = schema.Description
		return &stated
	}
	for name, member := range schema.Properties {
		schema.Properties[name] = InPlace(r, member)
	}
	schema.Items = InPlace(r, schema.Items)
	if values, ok := schema.AdditionalProperties.(*huma.Schema); ok {
		schema.AdditionalProperties = InPlace(r, values)
	}
	for _, arms := range [][]*huma.Schema{schema.AnyOf, schema.OneOf, schema.AllOf} {
		for index, arm := range arms {
			arms[index] = InPlace(r, arm)
		}
	}
	return schema
}

func typeSet(types []reflect.Type) map[reflect.Type]bool {
	set := make(map[reflect.Type]bool, len(types))
	for _, t := range types {
		set[t] = true
	}
	return set
}

// followFields gives each member of schema, the schema of the struct t, what only its Go field says.
//
// A pointer, a map and a list can be null where encoding/json writes them when they are nil. Huma
// lets a pointer to a scalar be null, and loses it for an object and for a type that is read through
// an alias; it lets every list be null, also one that is left out when it is nil. The tag
// nullable:"false" says that the server never leaves the field nil.
//
// A pointer to a number has no format but the one that its format tag gives, since today's document
// states none there and oasdiff counts a new format in a request as a break.
//
// The members are the ones that Huma gave the schema, each by its name: a field that has none there
// is passed over.
func followFields(schema *huma.Schema, t reflect.Type) {
	for _, field := range reflect.VisibleFields(t) {
		if !field.IsExported() {
			continue
		}
		name, options, _ := strings.Cut(field.Tag.Get("json"), ",")
		if name == "" && !field.Anonymous {
			name = field.Name
		}
		member := schema.Properties[name]
		if member == nil {
			continue
		}
		if _, given := field.Tag.Lookup("format"); !given && pointsToNumber(field.Type) {
			plain := *member
			plain.Format = ""
			member = &plain
		}
		switch kind := field.Type.Kind(); {
		case kind == reflect.Slice && member.Type == huma.TypeArray && omitsNil(options):
			listed := *member
			listed.Nullable = false
			member = &listed
		case (kind == reflect.Pointer || kind == reflect.Map) && !omitsNil(options) && field.Tag.Get("nullable") != "false":
			member = orNull(member)
		}
		schema.Properties[name] = member
	}
}

// pointsToNumber reports whether t points to a number whose schema Huma derives from its kind.
func pointsToNumber(t reflect.Type) bool {
	if t.Kind() != reflect.Pointer || t.Implements(reflect.TypeFor[huma.SchemaProvider]()) {
		return false
	}
	switch t.Elem().Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64:
		return true
	}
	return false
}

func orNull(member *huma.Schema) *huma.Schema {
	value := *member
	if value.Type != "" {
		value.Nullable = true
		return &value
	}
	if value.Ref == "" && len(value.AnyOf)+len(value.OneOf)+len(value.AllOf) == 0 {
		return member
	}
	value.Description = ""
	return &huma.Schema{Description: member.Description, AnyOf: []*huma.Schema{&value, {Type: huma.TypeNull}}}
}

func omitsNil(options string) bool {
	each := strings.Split(options, ",")
	return slices.Contains(each, "omitempty") || slices.Contains(each, "omitzero")
}

// finishValues gives each value in schema, wherever it stands, what today's document states of it: an
// enum that can be null lists null, since a value has to be one that its enum lists, and bytes have the
// format base64, or the one of their format tag, where Huma states a contentEncoding.
func finishValues(schema *huma.Schema) {
	if schema == nil {
		return
	}
	if schema.Nullable && len(schema.Enum) > 0 && !slices.Contains(schema.Enum, nil) {
		schema.Enum = append(slices.Clip(schema.Enum), nil)
	}
	if schema.ContentEncoding == "base64" {
		schema.Format, schema.ContentEncoding = cmp.Or(schema.Format, "base64"), ""
	}
	for _, member := range schema.Properties {
		finishValues(member)
	}
	finishValues(schema.Items)
	if values, ok := schema.AdditionalProperties.(*huma.Schema); ok {
		finishValues(values)
	}
	for _, arm := range slices.Concat(schema.AnyOf, schema.OneOf, schema.AllOf) {
		finishValues(arm)
	}
}

// taggedRequired is the members of t tagged required:"true", the only ones that a request body
// requires.
func taggedRequired(t reflect.Type) []string {
	var required []string
	for _, field := range reflect.VisibleFields(t) {
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if !field.IsExported() || name == "-" || field.Tag.Get("required") != "true" {
			continue
		}
		if name == "" {
			name = field.Name
		}
		required = append(required, name)
	}
	return required
}
