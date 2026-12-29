// Package humadoctest compares what the types of the modules' operations write as JSON with what
// the document states, for the tests of the packages that join the two.
package humadoctest

import (
	"encoding"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// writeRecipients is the member that the server adds to an answer which names a write's recipients,
// so the document states it on a type that never writes it.
const writeRecipients = "write_recipients"

// MemberFaults encodes a filled value of each type that an operation of operations answers or reads
// as JSON at version, and compares the member names of each object in it with the ones that schemas,
// the component schemas of version's document, state there. Huma leaves the members of an embedded
// unexported struct out of a schema, and encoding/json writes them, so such a type has no other
// error. It encodes an empty value of each struct in those types too: where that writes null for a
// member, the member's schema must allow null, unless its author tags it nullable:"false", which says
// that no value the server writes leaves it empty. names are the schema names that the document was
// built with.
//
// Each fault names the operation, the type, the place and the member. uncompared names each place
// where a filled value tells nothing: a type that writes its own JSON and refuses the value, or
// writes no member of it. A type that refuses its empty value too leaves the whole answer around it
// uncompared.
func MemberFaults(version int, operations []routing.OperationFacts, schemas map[string]json.RawMessage, names map[reflect.Type]string) (faults, uncompared []string) {
	registry := routing.NewRegistry(names)
	c := &comparison{version: version, names: names, schemas: schemas, registry: registry, compared: map[string]bool{}, emptied: map[reflect.Type]bool{}}
	seen := map[reflect.Type]bool{}
	for _, facts := range operations {
		if _, served := facts.Registration(version); !served {
			continue
		}
		for _, value := range JSONValues(facts) {
			t := reflect.TypeOf(value)
			if t == nil || seen[t] {
				continue
			}
			seen[t] = true
			c.root = facts.Ref.Method + " " + facts.Ref.Path + ": " + routing.GoTypeName(t)
			c.compareType(t)
		}
	}
	return slices.Compact(slices.Sorted(slices.Values(c.faults))), slices.Compact(slices.Sorted(slices.Values(c.uncompared)))
}

// JSONValues is a value of each type that the operation of facts reads or answers as JSON.
func JSONValues(facts routing.OperationFacts) []any {
	values := []any{facts.Body.Type}
	for _, arm := range slices.Sorted(maps.Keys(facts.Body.Arms)) {
		values = append(values, facts.Body.Arms[arm])
	}
	values = append(append(values, facts.Answers.Response, facts.Answers.Advice), facts.Answers.OtherAdvice...)
	for _, answer := range slices.Concat(facts.Answers.Also, facts.Answers.Refusals) {
		values = append(append(values, answer.Body, answer.Advice), answer.OtherAdvice...)
	}
	return values
}

type comparison struct {
	version            int
	names              map[reflect.Type]string
	schemas            map[string]json.RawMessage
	registry           huma.Registry
	compared           map[string]bool
	root               string
	structs            []reached
	stated             map[string]map[string]any
	refused            []string
	emptied            map[reflect.Type]bool
	faults, uncompared []string
}

// reached is a struct type that a filled value holds, and the first place that holds it.
type reached struct {
	t     reflect.Type
	place string
}

func (c *comparison) schemaOf(t reflect.Type) (schema map[string]any, err error) {
	c.registry.Schema(t, true, "")
	// A struct with no name has no component in the document, so a finished registry has to state it.
	registry := routing.NewRegistry(c.names)
	stated := registry.Schema(t, true, "")
	routing.FinishSchemas(registry, c.version, routing.SchemaSets{})
	encoded, err := json.Marshal(routing.InPlace(registry, stated))
	if err != nil {
		return nil, err
	}
	return schema, json.Unmarshal(encoded, &schema)
}

func (c *comparison) compareType(t reflect.Type) {
	c.structs, c.refused, c.stated = nil, nil, map[string]map[string]any{}
	value := reflect.New(t).Elem()
	c.reach(t, "")
	c.fill(value, "", map[reflect.Type]int{})
	written, err := encode(value)
	if err != nil {
		c.leave("", "no member of it is compared, since a type in it refuses its empty value too: "+err.Error())
		return
	}
	schema, err := c.schemaOf(t)
	if err != nil {
		c.leave("", "its schema: "+err.Error())
		return
	}
	var read any
	if err := json.Unmarshal(written, &read); err != nil {
		c.leave("", err.Error())
		return
	}
	c.compare(read, schema, "")
	components := map[reflect.Type]string{}
	for name := range c.registry.Map() {
		components[c.registry.TypeFromRef(routing.SchemaPrefix+name)] = name
	}
	for _, held := range c.structs {
		if c.emptied[held.t] {
			continue
		}
		// A struct below a member that the document lacks has no schema there to compare, and the
		// name it wants can be another type's. The filled value has named the member.
		if held.t.Name() == "" {
			// The document states it in the place that holds it, where the filled value was compared.
			if schema, ok := c.stated[held.place]; ok {
				c.compareEmpty(held, schema)
			}
		} else if name, ok := components[held.t]; ok {
			c.compareEmpty(held, map[string]any{"$ref": routing.SchemaPrefix + name})
		} else if statesItsOwnSchema(held.t) {
			schema, err := c.schemaOf(held.t)
			if err != nil {
				c.leave(held.place, "its schema: "+err.Error())
				continue
			}
			c.compareEmpty(held, schema)
		}
	}
}

func statesItsOwnSchema(t reflect.Type) bool {
	provider := reflect.TypeFor[huma.SchemaProvider]()
	return t.Implements(provider) || reflect.PointerTo(t).Implements(provider)
}

// reach notes t, where it is a struct, for its empty value to be compared.
func (c *comparison) reach(t reflect.Type, place string) {
	if t.Kind() == reflect.Struct && t != reflect.TypeFor[time.Time]() {
		c.structs = append(c.structs, reached{t: t, place: place})
	}
}

func (c *comparison) compareEmpty(held reached, schema map[string]any) {
	c.emptied[held.t] = true
	written, err := encode(reflect.New(held.t).Elem())
	if err != nil {
		c.leave(held.place, routing.GoTypeName(held.t)+" refuses its empty value: "+err.Error())
		return
	}
	var members any
	if err := json.Unmarshal(written, &members); err != nil {
		c.leave(held.place, err.Error())
		return
	}
	if object, ok := members.(map[string]any); ok {
		c.compareNulls(held.t, object, schema, held.place)
	}
}

func (c *comparison) compareNulls(t reflect.Type, members, schema map[string]any, place string) {
	stated := form{properties: map[string]map[string]any{}}
	c.read(schema, &stated)
	fields := map[string]reflect.StructField{}
	for _, field := range reflect.VisibleFields(t) {
		if field.IsExported() {
			fields[strings.TrimPrefix(placeOf(field), ".")] = field
		}
	}
	for _, name := range slices.Sorted(maps.Keys(members)) {
		property, ok := stated.properties[name]
		if !ok {
			continue
		}
		field := fields[name]
		switch member := members[name].(type) {
		case nil:
			if field.Tag.Get("nullable") != "false" && !AllowsNull(property, c.schemas) {
				c.faults = append(c.faults, fmt.Sprintf("%s writes null for %s where it is empty, and its schema allows none", c.at(place), name))
			}
		case map[string]any:
			if field.Type != nil && field.Type.Kind() == reflect.Struct && field.Type.Name() == "" {
				c.compareNulls(field.Type, member, property, place+"."+name)
			}
		}
	}
}

// AllowsNull reports whether every keyword of schema that bounds a value lets null through. schemas
// are the component schemas that its references name.
func AllowsNull(schema map[string]any, schemas map[string]json.RawMessage) bool {
	allows := func(part any) bool { return AllowsNull(part.(map[string]any), schemas) }
	if reference, ok := schema["$ref"].(string); ok {
		var component map[string]any
		if json.Unmarshal(schemas[strings.TrimPrefix(reference, routing.SchemaPrefix)], &component) != nil || !allows(component) {
			return false
		}
	}
	if kinds := kindsOf(schema); kinds != nil && !slices.Contains(kinds, any("null")) {
		return false
	}
	if values, ok := schema["enum"].([]any); ok && !slices.Contains(values, nil) {
		return false
	}
	for _, keyword := range []string{"anyOf", "oneOf"} {
		if arms, ok := schema[keyword].([]any); ok && !slices.ContainsFunc(arms, allows) {
			return false
		}
	}
	if parts, ok := schema["allOf"].([]any); ok && slices.ContainsFunc(parts, func(part any) bool { return !allows(part) }) {
		return false
	}
	return schema["const"] == nil
}

func kindsOf(schema map[string]any) []any {
	switch kind := schema["type"].(type) {
	case string:
		return []any{kind}
	case []any:
		return kind
	}
	return nil
}

func (c *comparison) at(place string) string {
	if place == "" {
		return c.root
	}
	return c.root + " at " + strings.TrimPrefix(place, ".")
}

func (c *comparison) leave(place, why string) {
	c.uncompared = append(c.uncompared, c.at(place)+": "+why)
}

// fill gives value's every pointer, slice and map one element, and every scalar a value that
// omitempty and omitzero write. A struct that holds itself is filled twice and no deeper, so the
// first of the two is whole.
func (c *comparison) fill(value reflect.Value, place string, open map[reflect.Type]int) {
	t := value.Type()
	if t == reflect.TypeFor[time.Time]() {
		value.Set(reflect.ValueOf(time.Date(2026, 1, 2, 3, 4, 5, 6000, time.UTC)))
		return
	}
	switch value.Kind() {
	case reflect.Bool:
		value.SetBool(true)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		value.SetInt(1)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		value.SetUint(1)
	case reflect.Float32, reflect.Float64:
		value.SetFloat(1.5)
	case reflect.String:
		// A type can write one of its strings as the JSON that it holds, so the text is JSON too.
		value.SetString("1")
	case reflect.Pointer:
		if open[t.Elem()] == 2 {
			return
		}
		value.Set(reflect.New(t.Elem()))
		c.reach(t.Elem(), place)
		c.fill(value.Elem(), place, open)
	case reflect.Slice:
		if t.Elem().Kind() == reflect.Uint8 {
			// The one text that a json.RawMessage writes and any other slice of bytes encodes.
			value.SetBytes([]byte("{}"))
			return
		}
		if held(t.Elem(), open) {
			return
		}
		value.Set(reflect.MakeSlice(t, 1, 1))
		c.reach(t.Elem(), place+"[]")
		c.fill(value.Index(0), place+"[]", open)
	case reflect.Array:
		c.reach(t.Elem(), place+"[]")
		for index := range value.Len() {
			c.fill(value.Index(index), place+"[]", open)
		}
	case reflect.Map:
		if held(t.Elem(), open) {
			return
		}
		key, element := reflect.New(t.Key()).Elem(), reflect.New(t.Elem()).Elem()
		c.fill(key, place, open)
		c.reach(t.Elem(), place+".*")
		c.fill(element, place+".*", open)
		value.Set(reflect.MakeMap(t))
		value.SetMapIndex(key, element)
	case reflect.Struct:
		if open[t] == 2 {
			return
		}
		open[t]++
		for index := range t.NumField() {
			field := t.Field(index)
			if field.IsExported() || field.Anonymous && isStruct(field.Type) {
				// An embedded struct's members are its holder's, and an unnamed one is compared in it.
				member, at := value.Field(index), placeOf(field)
				if !field.IsExported() && member.Kind() == reflect.Pointer {
					// encoding/json writes its members, though only its own package can set it.
					member = reflect.NewAt(field.Type, member.Addr().UnsafePointer()).Elem()
				}
				switch {
				case at != "" && field.Type.Name() != "":
					c.reach(field.Type, place+at)
				case at == "" && member.Kind() == reflect.Pointer && open[field.Type.Elem()] < 2:
					member.Set(reflect.New(field.Type.Elem()))
					member = member.Elem()
				}
				c.fill(member, place+at, open)
			}
		}
		open[t]--
	}
	if writesItsOwnJSON(t) && value.CanInterface() {
		if _, err := encode(value); err != nil {
			c.leave(place, routing.GoTypeName(t)+" writes its own JSON, and refuses a filled value: "+err.Error())
			c.refused = append(c.refused, place)
			value.SetZero()
		}
	}
}

func isStruct(t reflect.Type) bool {
	return t.Kind() == reflect.Struct || t.Kind() == reflect.Pointer && t.Elem().Kind() == reflect.Struct
}

// held reports whether t is, or points to, a struct that is filled twice already.
func held(t reflect.Type, open map[reflect.Type]int) bool {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return open[t] == 2
}

func placeOf(field reflect.StructField) string {
	name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
	switch {
	case name != "":
		return "." + name
	case field.Anonymous:
		return ""
	}
	return "." + field.Name
}

func writesItsOwnJSON(t reflect.Type) bool {
	for _, each := range []reflect.Type{t, reflect.PointerTo(t)} {
		if each.Implements(reflect.TypeFor[json.Marshaler]()) || each.Implements(reflect.TypeFor[encoding.TextMarshaler]()) {
			return t.Kind() != reflect.Pointer
		}
	}
	return false
}

// encode is value's JSON, and the reason where its own method refuses or panics.
func encode(value reflect.Value) (written []byte, err error) {
	defer func() {
		if fault := recover(); fault != nil {
			err = fmt.Errorf("it panicked: %v", fault)
		}
	}()
	written, err = json.Marshal(value.Addr().Interface())
	if refused, ok := errors.AsType[*json.MarshalerError](err); ok {
		err = refused.Err
	}
	return written, err
}

// form is what a schema states of a value, the arms of a union and the parts of a composition
// taken together.
type form struct {
	names      []string
	properties map[string]map[string]any
	items      map[string]any
	values     map[string]any
	open       bool
	scalar     bool
}

func (stated form) name() string {
	if len(stated.names) == 0 {
		return "its schema"
	}
	return "the schema " + strings.Join(stated.names, " and ")
}

func (c *comparison) read(schema map[string]any, into *form) {
	if reference, ok := schema["$ref"].(string); ok {
		name := strings.TrimPrefix(reference, routing.SchemaPrefix)
		var component map[string]any
		if err := json.Unmarshal(c.schemas[name], &component); err != nil {
			c.faults = append(c.faults, c.root+": the document holds no schema "+name)
			return
		}
		into.names = append(into.names, name)
		c.read(component, into)
	}
	for _, keyword := range []string{"allOf", "anyOf", "oneOf"} {
		arms, _ := schema[keyword].([]any)
		for _, arm := range arms {
			c.read(arm.(map[string]any), into)
		}
	}
	into.scalar = into.scalar || slices.ContainsFunc(kindsOf(schema), func(kind any) bool {
		return kind != "object" && kind != "array" && kind != "null"
	})
	properties, _ := schema["properties"].(map[string]any)
	for name, property := range properties {
		into.properties[name] = property.(map[string]any)
	}
	if items, ok := schema["items"].(map[string]any); ok {
		into.items = items
	}
	switch additional := schema["additionalProperties"].(type) {
	case map[string]any:
		into.values, into.open = additional, true
	case bool:
		into.open = into.open || additional
	}
}

func (c *comparison) compare(written any, schema map[string]any, place string) {
	stated := form{properties: map[string]map[string]any{}}
	c.read(schema, &stated)
	switch written := written.(type) {
	case []any:
		if stated.items != nil {
			for _, element := range written {
				c.compare(element, stated.items, place+"[]")
			}
		}
	case map[string]any:
		c.stated[place] = schema
		c.compareObject(written, stated, place)
	case nil:
	default:
		switch {
		case len(stated.properties) == 0:
		case stated.scalar:
			c.leave(place, "a filled value writes no object, so the members that its schema states are not compared")
		default:
			c.faults = append(c.faults, fmt.Sprintf("%s writes no object, and %s states one", c.at(place), stated.name()))
		}
	}
}

// isEmptied reports whether the value at place is, or is held by, one that refused to be filled.
func (c *comparison) isEmptied(place string) bool {
	return slices.ContainsFunc(c.refused, func(refused string) bool {
		return strings.HasPrefix(place+".", refused+".") || strings.HasPrefix(place, refused+"[")
	})
}

func (c *comparison) compareObject(written map[string]any, stated form, place string) {
	// An empty value shows what it writes and nothing of what it leaves out, so another place has to
	// show the rest of its schema.
	filled := !c.isEmptied(place)
	names, schema := strings.Join(stated.names, " and "), stated.name()
	if c.compared[names] {
		return
	}
	if len(written) == 0 && len(stated.properties) > 0 {
		if filled {
			c.leave(place, "a filled value writes no member, and "+schema+" states some")
		}
		return
	}
	if names != "" && filled {
		c.compared[names] = true
	}
	for _, name := range slices.Sorted(maps.Keys(written)) {
		property, ok := stated.properties[name]
		switch {
		case ok:
			c.compare(written[name], property, place+"."+name)
		case stated.values != nil:
			c.compare(written[name], stated.values, place+".*")
		case !stated.open:
			c.faults = append(c.faults, fmt.Sprintf("%s writes %s, and %s does not state it", c.at(place), name, schema))
		}
	}
	if !filled {
		return
	}
	for name := range stated.properties {
		if _, ok := written[name]; !ok && name != writeRecipients {
			c.faults = append(c.faults, fmt.Sprintf("%s never writes %s, which %s states", c.at(place), name, schema))
		}
	}
}
