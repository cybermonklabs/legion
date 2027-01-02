package routing

import (
	"cmp"
	"encoding"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/danielgtaylor/huma/v2"
)

// SchemaSets holds the types that FinishSchemas reads for one version, as the route table's emitter
// derives them from the routes it sees.
//
// Requests holds each type that a request body reaches, and no answer: its object stays open in
// /api/v2, and it requires only the members tagged required:"true". LeftOutAtACut holds each member
// that an answer at a past time leaves out, which its object does not require. WriteRecipients is the
// type of the member of a write's answer that names who the write reaches. Unparsed holds the schema of each
// member that a handler reads from its bytes: a json.RawMessage, of which its type says nothing.
type SchemaSets struct {
	Requests        []reflect.Type
	LeftOutAtACut   map[SchemaMember]bool
	WriteRecipients reflect.Type
	Unparsed        map[SchemaMember]UnparsedSchema
}

// UnparsedSchema is the schema of GoType, or Fragment where no Go type states it. Nullable lets the value
// be null too, and MapValues makes the member a map of such values.
type UnparsedSchema struct {
	GoType    reflect.Type
	Fragment  map[string]any
	Nullable  bool
	MapValues bool
}

// SchemaMember is the member Name of the object that Owner is written as.
type SchemaMember struct {
	Owner reflect.Type
	Name  string
}

type proxied struct {
	of   reflect.Type
	name string
}

var proxies sync.Map

// NewRegistry returns Huma's map registry, the one type into which Huma copies its configuration's
// schema settings, with a namer that names each type as the route table's emitter does: its own
// name method, then overrides, then the name its proxy was registered under, then
// SchemaName. An int and an unsigned integer get no format, which Huma would give each and
// the document gives none.
//
// A struct with no name of its own is named by its Go text (IsUnnamed). Huma finds a type that it
// has seen by its name alone, so a name made from the member's, which two such structs can share,
// would give the one's schema for the other.
//
// It panics where two types that get a component each want one name.
func NewRegistry(overrides map[reflect.Type]string) huma.Registry {
	owners := map[string]reflect.Type{}
	registry := huma.NewMapRegistry(SchemaPrefix, func(t reflect.Type, hint string) string {
		for t.Kind() == reflect.Pointer {
			t = t.Elem()
		}
		name := typeName(t, overrides)
		if name == "" && t.Kind() == reflect.Struct {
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

// Alias makes r read proxy in place of t, and names proxy's schema name. A proxy stands for one type
// under one name in every registry, since Huma gives the namer the proxy and never the type it
// stands for; it panics on a second one.
func Alias(r huma.Registry, t, proxy reflect.Type, name string) {
	if held, loaded := proxies.LoadOrStore(proxy, proxied{of: t, name: name}); loaded && held != (proxied{of: t, name: name}) {
		panic(fmt.Sprintf("proxy %s stands for %s as %s, not for %s as %s",
			GoTypeName(proxy), GoTypeName(held.(proxied).of), held.(proxied).name, GoTypeName(t), name))
	}
	r.RegisterTypeAlias(t, proxy)
}

// FinishSchemas is the pass after the build. It gives each request body's object the members tagged
// required:"true" as its required ones, closes each other object in /api/v2 and none in /api/v1, and
// states each struct that has no name where another component holds it (InPlace). The rest is what
// Huma does not read as the document states it:
//
//   - A pointer, a map and a list can be null where encoding/json writes them when they are nil.
//     Huma lets a pointer to a scalar be null, and loses it for an object and for a type that is
//     read through an alias; it lets every list be null, also one that is left out when it is nil,
//     and a pointer to a scalar that omitzero leaves out. The tag nullable:"false" says that the
//     server never leaves the field nil, and nullable:"true" that a field is null at times though it
//     is left out when it is nil. Huma refuses that tag on a pointer to an object, which says the
//     same by ornull:"true".
//   - A pointer to a number has no format but the one that its format tag gives, since oasdiff
//     counts a new format in a request as a break.
//   - An enum that can be null lists null, since a value has to be one that its enum lists.
//   - A field with a closedset tag lists the values of its set, in version 1 only with the tag's
//     option v1, and takes no null where the field is required.
//   - Bytes have the format base64, or the one of their format tag, where Huma states a
//     contentEncoding.
//   - A type that states its schema in place (JSONSchemaBytes and InlineJSONSchema, which the route
//     table's emitter reads) has that schema as a field, and as what a field lists or maps to.
//   - The tag description is a field's text where it has no doc, the one tag that Huma reads.
//   - A member of a struct that is embedded by pointer is not required, since encoding/json leaves it out
//     where that pointer is nil.
//   - A member that a handler reads from its bytes has the schema that sets states for it (Unparsed).
func FinishSchemas(r huma.Registry, version int, sets SchemaSets) {
	registerUnparsed(r, sets.Unparsed)
	requests := typeSet(sets.Requests)
	components := r.Map()
	for _, name := range slices.Sorted(maps.Keys(components)) {
		schema := components[name]
		finishValues(schema)
		built := r.TypeFromRef(SchemaPrefix + name)
		if built == nil || built.Kind() != reflect.Struct || schema.Type != huma.TypeObject {
			continue
		}
		of := standsFor(built)
		followFields(schema, built, version, func(member string) *huma.Schema {
			unparsed, stated := sets.Unparsed[SchemaMember{Owner: of, Name: member}]
			if !stated {
				return nil
			}
			return unparsed.schema(r)
		})
		schema.AdditionalProperties = nil
		switch {
		case requests[of]:
			schema.Required = taggedRequired(built)
		case version == 2:
			schema.AdditionalProperties = false
		}
		schema.Required = slices.DeleteFunc(schema.Required, func(member string) bool {
			return sets.LeftOutAtACut[SchemaMember{Owner: of, Name: member}]
		})
		schema.PrecomputeMessages()
	}
	for name, schema := range components {
		if !IsUnnamed(name) {
			InPlace(r, schema)
		}
	}
}

func standsFor(built reflect.Type) reflect.Type {
	if proxy, ok := proxies.Load(built); ok {
		return proxy.(proxied).of
	}
	return built
}

// registerUnparsed gives r a component of each type that an unparsed member of one of its components holds,
// until none of those holds another that r lacks.
func registerUnparsed(r huma.Registry, unparsed map[SchemaMember]UnparsedSchema) {
	for held := -1; held < len(r.Map()); {
		held = len(r.Map())
		for name := range maps.Clone(r.Map()) {
			built := r.TypeFromRef(SchemaPrefix + name)
			if built == nil {
				continue
			}
			for member, schema := range unparsed {
				if member.Owner == standsFor(built) && schema.GoType != nil {
					r.Schema(schema.GoType, true, "")
				}
			}
		}
	}
}

func (unparsed UnparsedSchema) schema(r huma.Registry) *huma.Schema {
	value := &huma.Schema{}
	if unparsed.GoType != nil {
		value = r.Schema(unparsed.GoType, true, "")
	} else if encoded, err := json.Marshal(unparsed.Fragment); err != nil {
		panic(fmt.Sprintf("write the schema of an unparsed member: %v", err))
	} else if err := json.Unmarshal(encoded, value); err != nil {
		panic(fmt.Sprintf("the schema %s of an unparsed member: %v", encoded, err))
	}
	if unparsed.Nullable {
		value = &huma.Schema{AnyOf: []*huma.Schema{value, {Type: huma.TypeNull}}}
	}
	if unparsed.MapValues {
		value = &huma.Schema{Type: huma.TypeObject, AdditionalProperties: value}
	}
	return value
}

// IsUnnamed reports whether the component name is that of a struct with no name of its own, which is
// its Go text. The document states such a struct where it is held (InPlace) and holds no component of
// it.
func IsUnnamed(name string) bool { return strings.HasPrefix(name, "struct {") }

// InPlace is schema with each struct that has no name stated where schema holds it, since the
// document holds no component of one. FinishSchemas has finished r.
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

func followFields(schema *huma.Schema, t reflect.Type, version int, unparsed func(member string) *huma.Schema) {
	for _, field := range reflect.VisibleFields(t) {
		if !OnWire(field) {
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
		if behindPointer(t, field) {
			schema.Required = slices.DeleteFunc(schema.Required, func(required string) bool { return required == name })
		}
		stated := unparsed(name)
		if stated != nil {
			member = stated
		} else {
			member = statedInPlace(member, field.Type)
		}
		if text := cmp.Or(field.Tag.Get("doc"), field.Tag.Get("description")); text != "" {
			described := *member
			described.Description = text
			member = &described
		}
		if stated != nil {
			schema.Properties[name] = member
			continue
		}
		if _, given := field.Tag.Lookup("format"); !given && pointsToNumber(field.Type) {
			plain := *member
			plain.Format = ""
			member = &plain
		}
		if set, listed := listedSet(field, version); listed {
			member = listing(member, set)
			if field.Tag.Get("required") == "true" {
				member.Nullable = false
				schema.Properties[name] = member
				continue
			}
		}
		orNil := field.Tag.Get("ornull") == "true"
		switch kind := field.Type.Kind(); {
		case (kind == reflect.Slice && member.Type == huma.TypeArray || kind == reflect.Pointer) && omitsNil(options) && field.Tag.Get("nullable") != "true" && !orNil:
			written := *member
			written.Nullable = false
			member = &written
		case (kind == reflect.Pointer || kind == reflect.Map) && (!omitsNil(options) || orNil) && field.Tag.Get("nullable") != "false":
			member = orNull(member, inlineSchemaType(field.Type) && field.Tag.Get("doc") == "" && field.Tag.Get("description") == "")
		}
		listNull(member)
		schema.Properties[name] = member
	}
}

func behindPointer(t reflect.Type, field reflect.StructField) bool {
	for _, index := range field.Index[:len(field.Index)-1] {
		embedded := t.Field(index).Type
		if embedded.Kind() == reflect.Pointer {
			return true
		}
		t = embedded
	}
	return false
}

// listClosedSets gives each member with a closedset tag of a component of r the values of its set, for
// Huma's check of a request: Huma knows nothing of the tag.
func listClosedSets(r huma.Registry) {
	for name, schema := range r.Map() {
		built := r.TypeFromRef(SchemaPrefix + name)
		if built == nil || built.Kind() != reflect.Struct || schema.Type != huma.TypeObject {
			continue
		}
		for _, field := range reflect.VisibleFields(built) {
			values, listed := listedSet(field, 2)
			member, _, _ := strings.Cut(field.Tag.Get("json"), ",")
			if stated := schema.Properties[cmp.Or(member, field.Name)]; listed && stated != nil {
				schema.Properties[cmp.Or(member, field.Name)] = listing(stated, values)
			}
		}
		schema.PrecomputeMessages()
	}
}

type inlineSchemaValue interface {
	JSONSchemaBytes() ([]byte, error)
	InlineJSONSchema()
}

func inlineSchemaType(t reflect.Type) bool {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t.Implements(reflect.TypeFor[inlineSchemaValue]())
}

func statedInPlace(member *huma.Schema, t reflect.Type) *huma.Schema {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	stated, ok := reflect.Zero(t).Interface().(inlineSchemaValue)
	if !ok {
		switch values, mapped := member.AdditionalProperties.(*huma.Schema); {
		case t.Kind() == reflect.Map && mapped:
			member.AdditionalProperties = statedInPlace(values, t.Elem())
		case (t.Kind() == reflect.Slice || t.Kind() == reflect.Array) && member.Items != nil:
			member.Items = statedInPlace(member.Items, t.Elem())
		}
		return member
	}
	schema := &huma.Schema{}
	encoded, err := stated.JSONSchemaBytes()
	if err == nil {
		err = json.Unmarshal(encoded, schema)
	}
	if err != nil {
		panic(fmt.Sprintf("the schema that %s states: %v", GoTypeName(t), err))
	}
	return schema
}

func listedSet(field reflect.StructField, version int) (values []string, listed bool) {
	tag, tagged := field.Tag.Lookup("closedset")
	name, option, _ := strings.Cut(tag, ",")
	if !tagged || version == 1 && option != "v1" {
		return nil, false
	}
	values, known := ClosedSets[name]
	if !known {
		panic(fmt.Sprintf("the closedset tag of the field %s names %q, which is no set of ClosedSets", field.Name, name))
	}
	return values, true
}

func listing(member *huma.Schema, values []string) *huma.Schema {
	written := *member
	holder := &written
	if written.Items != nil {
		items := *written.Items
		written.Items, holder = &items, &items
	}
	holder.Enum = make([]any, len(values))
	for index, value := range values {
		holder.Enum[index] = value
	}
	return &written
}

func listNull(schema *huma.Schema) {
	if schema.Nullable && len(schema.Enum) > 0 && !slices.Contains(schema.Enum, nil) {
		schema.Enum = append(slices.Clip(schema.Enum), nil)
	}
}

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

func orNull(member *huma.Schema, typeDescription bool) *huma.Schema {
	value := *member
	if value.Type != "" {
		value.Nullable = true
		return &value
	}
	if value.Ref == "" && len(value.AnyOf)+len(value.OneOf)+len(value.AllOf) == 0 {
		return member
	}
	description := member.Description
	if typeDescription {
		description = ""
	} else {
		value.Description = ""
	}
	return &huma.Schema{Description: description, AnyOf: []*huma.Schema{&value, {Type: huma.TypeNull}}}
}

func omitsNil(options string) bool {
	each := strings.Split(options, ",")
	return slices.Contains(each, "omitempty") || slices.Contains(each, "omitzero")
}

func finishValues(schema *huma.Schema) {
	if schema == nil {
		return
	}
	listNull(schema)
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

func taggedRequired(t reflect.Type) []string {
	var required []string
	for _, field := range reflect.VisibleFields(t) {
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if !OnWire(field) || name == "-" || field.Tag.Get("required") != "true" {
			continue
		}
		if name == "" {
			name = field.Name
		}
		required = append(required, name)
	}
	return required
}
