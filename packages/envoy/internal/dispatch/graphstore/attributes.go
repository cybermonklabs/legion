package graphstore

import (
	"bytes"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"reflect"
	"strings"
)

// Attributes is the shape of the JSON object stored for a node's supertag.
type Attributes interface {
	HasSupertag(string) bool
}

// NoAttributes covers supertags whose node rows store an empty attributes object.
type NoAttributes struct{}

func (NoAttributes) HasSupertag(name string) bool {
	switch name {
	case SupertagIssue, SupertagDocument, "document version", "block", "callout", SupertagAsk,
		"requirement", "plan_task", "check", "result", "decision", "reading",
		"criterion", "constraint", "lens", "risk", KindComment, SupertagMessage, KindPerson,
		KindSession, KindRole, KindPage, "interaction", "delivery_attempt", "component", "plan_role":
		return true
	default:
		return false
	}
}

// AttributeReadOption changes how graph reads decode the attributes column.
type AttributeReadOption uint8

// AllowUnknownAttributes lets a build read type nodes from a newer block schema.
// It does not allow a known attribute to change type.
const AllowUnknownAttributes AttributeReadOption = 1

// DecodeAttributes reads a stored object without accepting unknown names or null in
// non-nullable fields. Attribute structs use exact JSON names.
func DecodeAttributes[A Attributes](raw []byte, into *A) error {
	return decodeAttributes(raw, into, false)
}

func decodeAttributes[A Attributes](raw []byte, into *A, allowUnknown bool) error {
	shape := reflect.TypeFor[A]()
	if shape.Kind() != reflect.Struct {
		return fmt.Errorf("attributes require a struct, not %v", shape)
	}
	// A null member is the literal null, so an object without that text holds none to refuse.
	if string(raw) != "{}" && (len(raw) == 0 || raw[0] != '{' || bytes.Contains(raw, []byte("null"))) {
		if err := refuseNullAttributes(raw, shape); err != nil {
			return err
		}
	}
	return json.Unmarshal(raw, into, json.RejectUnknownMembers(!allowUnknown))
}

// JSON v2 would turn null into the zero value even for a string, number or bool.
// Inspect only top-level members; JSON v2 handles their names and all other type checks.
func refuseNullAttributes(raw []byte, shape reflect.Type) error {
	dec := jsontext.NewDecoder(bytes.NewBuffer(raw))
	start, err := dec.ReadToken()
	if err != nil {
		return err
	}
	if start.Kind() != jsontext.KindBeginObject {
		return fmt.Errorf("attributes must be a JSON object")
	}
	for dec.PeekKind() != jsontext.KindEndObject {
		if _, err := dec.ReadToken(); err != nil {
			return err
		}
		value, err := dec.ReadValue()
		if err != nil {
			return err
		}
		if value.Kind() != jsontext.KindNull {
			continue
		}
		name := dec.StackPointer().LastToken()
		if field, _ := attributeField(shape, name, nil); field != nil {
			switch field.Kind() {
			case reflect.Pointer, reflect.Slice, reflect.Map:
			default:
				return fmt.Errorf("attribute %q cannot be null", name)
			}
		}
	}
	return nil
}

type attributeEmbedding struct {
	shape  reflect.Type
	parent *attributeEmbedding
}

// The type-node structs promote schema fields into the same object; a
// shallower field takes precedence over a promoted one.
func attributeField(shape reflect.Type, name string, enclosing *attributeEmbedding) (reflect.Type, int) {
	for parent := enclosing; parent != nil; parent = parent.parent {
		if shape == parent.shape {
			return nil, 0
		}
	}
	current := attributeEmbedding{shape, enclosing}
	var found reflect.Type
	var depth int
	for field := range shape.Fields() {
		if !field.IsExported() {
			continue
		}
		jsonName, options, _ := strings.Cut(field.Tag.Get("json"), ",")
		if jsonName == "-" {
			continue
		}
		if jsonName == "" && (field.Anonymous || options == "embed") {
			typ := field.Type
			if typ.Kind() == reflect.Pointer {
				typ = typ.Elem()
			}
			if typ.Kind() == reflect.Struct {
				if inner, distance := attributeField(typ, name, &current); inner != nil && (found == nil || distance+1 < depth) {
					found, depth = inner, distance+1
				}
			}
			continue
		}
		if jsonName == "" {
			jsonName = field.Name
		}
		if jsonName == name {
			return field.Type, 0
		}
	}
	return found, depth
}

func encodeAttributes(supertag string, attributes Attributes) ([]byte, error) {
	if attributes == nil {
		return []byte("{}"), nil
	}
	if !attributes.HasSupertag(supertag) {
		return nil, fmt.Errorf("%T does not declare supertag %q", attributes, supertag)
	}
	return json.Marshal(attributes)
}
