package graphstore

import (
	"bytes"
	"encoding"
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
	if string(raw) != "{}" {
		if err := refuseNullAttributes(raw, shape); err != nil {
			return err
		}
	}
	return json.Unmarshal(raw, into, json.RejectUnknownMembers(!allowUnknown))
}

// JSON v2 would turn null into the zero value even for a string, number or bool.
// Walk the stored object by type; JSON v2 handles unknown keys and other type errors.
func refuseNullAttributes(raw []byte, shape reflect.Type) error {
	dec := jsontext.NewDecoder(bytes.NewBuffer(raw))
	if dec.PeekKind() != jsontext.KindBeginObject {
		if _, err := dec.ReadToken(); err != nil {
			return err
		}
		return fmt.Errorf("attributes must be a JSON object")
	}
	return walkAttributeNulls(dec, shape)
}

func walkAttributeNulls(dec *jsontext.Decoder, shape reflect.Type) error {
	if shape == nil {
		return dec.SkipValue()
	}
	kind := dec.PeekKind()
	switch kind {
	case jsontext.KindNull:
		if _, err := dec.ReadToken(); err != nil {
			return err
		}
		switch shape.Kind() {
		case reflect.Pointer, reflect.Slice, reflect.Map, reflect.Interface:
			return nil
		default:
			return fmt.Errorf("attribute %q cannot be null", dec.StackPointer())
		}
	case jsontext.KindBeginObject, jsontext.KindBeginArray:
	default:
		return dec.SkipValue()
	}

	for shape.Kind() == reflect.Pointer {
		shape = shape.Elem()
	}
	var end jsontext.Kind
	var element reflect.Type
	switch {
	case kind == jsontext.KindBeginObject && shape.Kind() == reflect.Struct:
		end = jsontext.KindEndObject
	case kind == jsontext.KindBeginObject && shape.Kind() == reflect.Map:
		end, element = jsontext.KindEndObject, shape.Elem()
	case kind == jsontext.KindBeginArray && (shape.Kind() == reflect.Slice || shape.Kind() == reflect.Array):
		end, element = jsontext.KindEndArray, shape.Elem()
	default:
		return dec.SkipValue()
	}
	// Custom decoders own the JSON shape below this value. A pointer has
	// both value and pointer receiver methods; both JSON packages use UnmarshalJSON.
	ptr := reflect.PointerTo(shape)
	if ptr.Implements(reflect.TypeFor[json.UnmarshalerFrom]()) ||
		ptr.Implements(reflect.TypeFor[json.Unmarshaler]()) ||
		ptr.Implements(reflect.TypeFor[encoding.TextUnmarshaler]()) {
		return dec.SkipValue()
	}

	if _, err := dec.ReadToken(); err != nil {
		return err
	}
	for dec.PeekKind() != end {
		child := element
		if kind == jsontext.KindBeginObject {
			if _, err := dec.ReadToken(); err != nil {
				return err
			}
			if element == nil {
				// Scalar values other than null cannot contain a null.
				switch dec.PeekKind() {
				case jsontext.KindNull, jsontext.KindBeginObject, jsontext.KindBeginArray:
					child, _ = attributeField(shape, dec.StackPointer().LastToken(), nil)
				}
			}
		}
		if err := walkAttributeNulls(dec, child); err != nil {
			return err
		}
	}
	_, err := dec.ReadToken()
	return err
}

type attributeEmbedding struct {
	shape  reflect.Type
	parent *attributeEmbedding
}

// The type-node structs promote schema fields into the same object; a
// shallower field takes precedence over a promoted one. As in json v2, an
// embedded field of an unexported type still promotes its exported fields.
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
		if !field.IsExported() && !field.Anonymous {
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
