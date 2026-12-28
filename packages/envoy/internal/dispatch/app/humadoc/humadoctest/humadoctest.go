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
// error. names are the schema names that the document was built with.
//
// Each fault names the operation, the type, the place and the member. uncompared names each place
// where a filled value tells nothing: a type that writes its own JSON and refuses the value, or
// writes no member of it. A type that refuses its empty value too leaves the whole answer around it
// uncompared.
func MemberFaults(version int, operations []routing.OperationFacts, schemas map[string]json.RawMessage, names map[reflect.Type]string) (faults, uncompared []string) {
	c := &comparison{schemas: schemas, compared: map[string]bool{}}
	registry := routing.NewRegistry(names)
	seen := map[reflect.Type]bool{}
	for _, facts := range operations {
		if _, served := facts.Registration(version); !served {
			continue
		}
		for _, value := range jsonTypes(facts) {
			t := reflect.TypeOf(value)
			if t == nil || seen[t] {
				continue
			}
			seen[t] = true
			c.root = facts.Ref.Method + " " + facts.Ref.Path + ": " + routing.GoTypeName(t)
			c.compareType(t, registry.Schema(t, true, ""))
		}
	}
	return slices.Compact(slices.Sorted(slices.Values(c.faults))), slices.Compact(slices.Sorted(slices.Values(c.uncompared)))
}

func jsonTypes(facts routing.OperationFacts) []any {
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
	schemas            map[string]json.RawMessage
	compared           map[string]bool
	root               string
	faults, uncompared []string
}

func (c *comparison) compareType(t reflect.Type, schema *huma.Schema) {
	value := reflect.New(t).Elem()
	c.fill(value, "", map[reflect.Type]int{})
	written, err := encode(value)
	if err != nil {
		c.leave("", "no member of it is compared, since a type in it refuses its empty value too: "+err.Error())
		return
	}
	stated, err := json.Marshal(schema)
	if err != nil {
		c.leave("", "its schema: "+err.Error())
		return
	}
	var read, form any
	if err := json.Unmarshal(written, &read); err != nil {
		c.leave("", err.Error())
		return
	}
	if err := json.Unmarshal(stated, &form); err != nil {
		c.leave("", "its schema: "+err.Error())
		return
	}
	c.compare(read, form.(map[string]any), "")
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
		value.SetString("x")
	case reflect.Pointer:
		if open[t.Elem()] == 2 {
			return
		}
		value.Set(reflect.New(t.Elem()))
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
		c.fill(value.Index(0), place+"[]", open)
	case reflect.Array:
		for index := range value.Len() {
			c.fill(value.Index(index), place+"[]", open)
		}
	case reflect.Map:
		if held(t.Elem(), open) {
			return
		}
		key, element := reflect.New(t.Key()).Elem(), reflect.New(t.Elem()).Elem()
		c.fill(key, place, open)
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
			switch {
			case !field.Anonymous && !field.IsExported():
			case !field.IsExported() && field.Type.Kind() != reflect.Struct:
				c.leave(place, routing.GoTypeName(t)+" embeds "+routing.GoTypeName(field.Type)+", which no other package can fill")
			default:
				c.fill(value.Field(index), place+placeOf(field), open)
			}
		}
		open[t]--
	}
	if writesItsOwnJSON(t) && value.CanInterface() {
		if _, err := encode(value); err != nil {
			c.leave(place, routing.GoTypeName(t)+" writes its own JSON, and refuses a filled value: "+err.Error())
			value.SetZero()
		}
	}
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
		c.compareObject(written, stated, place)
	case nil:
	default:
		if len(stated.properties) > 0 {
			c.leave(place, "it writes a value that is no object, and its schema states members")
		}
	}
}

func (c *comparison) compareObject(written map[string]any, stated form, place string) {
	schema := "its schema"
	if len(stated.names) > 0 {
		names := strings.Join(stated.names, " and ")
		if c.compared[names] {
			return
		}
		c.compared[names], schema = true, "the schema "+names
	}
	if len(written) == 0 && len(stated.properties) > 0 {
		c.leave(place, "a filled value writes no member, and "+schema+" states some")
		return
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
	for name := range stated.properties {
		if _, ok := written[name]; !ok && name != writeRecipients {
			c.faults = append(c.faults, fmt.Sprintf("%s never writes %s, which %s states", c.at(place), name, schema))
		}
	}
}
