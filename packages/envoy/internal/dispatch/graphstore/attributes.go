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
		"criterion", KindComment, SupertagMessage, KindPerson,
		KindSession, KindRole, KindPage, "delivery_attempt", "component", "plan_role":
		return true
	default:
		return false
	}
}

// LensAttributes is what a lens's row carries, as migration 20261123174710 declares both on the
// lens type: its verdict, where the write that invoked it names one (api's newLens), and the
// artifacts.id of the row of the document it stands on, which the store's write of its part_of
// records on a lens placed on a document or on a block of one and drops where a write moves it
// off one (queueLensArtifactIDs). A lens carrying neither holds the empty object.
type LensAttributes struct {
	Verdict    string `json:"verdict,omitzero"`
	ArtifactID string `json:"artifact_id,omitzero"`
}

func (LensAttributes) HasSupertag(name string) bool { return name == KindLens }

// RiskAttributes is what a risk's row carries, as migration 20261123174710 declares the three on
// the risk type: the failure it names, the sign it is seen coming by and what keeps it from
// happening. Every write of a risk (api's newRisk) carries all three.
type RiskAttributes struct {
	Heading      string `json:"heading"`
	EarlyWarning string `json:"early_warning"`
	Prevention   string `json:"prevention"`
}

func (RiskAttributes) HasSupertag(name string) bool { return name == KindRisk }

// ConstraintAttributes is what a constraint's row carries, as migration 20261123174710 declares
// the five on the constraint type: a standard with its reference - a catalogue constraint's
// primary source (AddLensKind) - or a measurement with its value and where it was taken. A write
// carries each field it names that is not blank (api's constraintAttributes) and no other.
type ConstraintAttributes struct {
	Standard    string `json:"standard,omitzero"`
	Reference   string `json:"reference,omitzero"`
	Measurement string `json:"measurement,omitzero"`
	Value       string `json:"value,omitzero"`
	TakenWhere  string `json:"taken_where,omitzero"`
}

func (ConstraintAttributes) HasSupertag(name string) bool { return name == KindConstraint }

// LensKindAttributes is what a lens_kind node of the catalogue carries: the words a person reads
// for that kind of lens (migration 20261123174710, AddLensKind).
type LensKindAttributes struct {
	Words string `json:"words"`
}

func (LensKindAttributes) HasSupertag(name string) bool { return name == KindLensKind }

// InteractionAttributes is what a run's interaction node carries (InteractionFacts): the words of
// its question, the moment it ends as RFC 3339 text in UTC, and the table that projects it
// (SourceGoingRequests). Its frames are value tuples alone, which no row carries.
type InteractionAttributes struct {
	Words  string `json:"words"`
	EndsAt string `json:"ends_at"`
	Source string `json:"source"`
}

func (InteractionAttributes) HasSupertag(name string) bool { return name == KindInteraction }

// PriorityAttributes holds the values projected from a priority's attribute tuples.
type PriorityAttributes struct {
	Title       string `json:"title"`
	Description string `json:"description"`
	Owner       string `json:"owner"`
	Rank        string `json:"rank"`
}

func (PriorityAttributes) HasSupertag(name string) bool { return name == "priority" }

// StepAttributes holds the stored attributes of a workflow step run node. Pointers distinguish
// absent fields from zero values such as step 0 or an empty string; Answers is JSON text.
type StepAttributes struct {
	Issue        *string         `json:"issue,omitzero"`
	Project      *string         `json:"project,omitzero"`
	Generation   *int64          `json:"generation,omitzero"`
	Task         *string         `json:"task,omitzero"`
	Step         *int            `json:"step,omitzero"`
	Kind         *string         `json:"kind,omitzero"`
	Role         *string         `json:"role,omitzero"`
	Type         *string         `json:"type,omitzero"`
	Agent        *string         `json:"agent,omitzero"`
	Session      *string         `json:"session,omitzero"`
	Model        *string         `json:"model,omitzero"`
	SetModel     *string         `json:"set_model,omitzero"`
	Answers      *jsontext.Value `json:"answers,omitzero"`
	StartedAt    *string         `json:"started_at,omitzero"`
	EndedAt      *string         `json:"ended_at,omitzero"`
	Result       *string         `json:"result,omitzero"`
	ReturnedTo   *int            `json:"returned_to,omitzero"`
	Report       *string         `json:"report,omitzero"`
	Rating       *int            `json:"rating,omitzero"`
	RatingReason *string         `json:"rating_reason,omitzero"`
	Experiment   *string         `json:"experiment,omitzero"`
	Variant      *string         `json:"variant,omitzero"`
	StartCommit  *string         `json:"start_commit,omitzero"`
	EndCommit    *string         `json:"end_commit,omitzero"`
	FixCheck     *string         `json:"fix_check,omitzero"`
}

func (StepAttributes) HasSupertag(name string) bool { return name == "step" }

// PlanAttributes holds the stored attributes of a workflow plan node. Pointers distinguish
// absent fields from zero values such as version 0 or an empty artifact_id; Tasks is JSON text.
type PlanAttributes struct {
	Issue      *string         `json:"issue,omitzero"`
	Project    *string         `json:"project,omitzero"`
	Generation *int64          `json:"generation,omitzero"`
	Source     *string         `json:"source,omitzero"`
	ArtifactID *string         `json:"artifact_id,omitzero"`
	Version    *int64          `json:"version,omitzero"`
	Tasks      *jsontext.Value `json:"tasks,omitzero"`
}

func (PlanAttributes) HasSupertag(name string) bool { return name == "plan" }

// attributeShape is an attribute struct as a node read decodes a row into it: the supertags the
// struct declares and the strict decode of a row into it (attributeShapeOf). A read picks the shape
// for the supertag of each node it reads (shapePick) and decodes through it (decodeNodeAttributes).
type attributeShape interface {
	declares(supertag string) bool
	decode(raw []byte, allowUnknown bool) (Attributes, error)
}

// attributeShapeOf is attribute struct A as an attributeShape.
type attributeShapeOf[A Attributes] struct{}

func (attributeShapeOf[A]) declares(supertag string) bool {
	var shape A
	return shape.HasSupertag(supertag)
}

func (attributeShapeOf[A]) decode(raw []byte, allowUnknown bool) (Attributes, error) {
	var decoded A
	if err := decodeAttributes(raw, &decoded, allowUnknown); err != nil {
		return nil, err
	}
	return decoded, nil
}

// storeAttributeShapes is every attribute struct of this package, each declaring its own
// supertags: what a read of a node of any supertag (ReadAnyNode, ScanAnyNode) decodes it into. No
// supertag of the migrated store is declared by two of them, nor by one of them and one of
// pmdoc/schemanodes' (that package's TestEverySupertagHasATypedStruct, which counts these through
// AttributeStructsDeclaring).
var storeAttributeShapes = [...]attributeShape{
	attributeShapeOf[NoAttributes]{}, attributeShapeOf[LensAttributes]{}, attributeShapeOf[RiskAttributes]{},
	attributeShapeOf[ConstraintAttributes]{}, attributeShapeOf[LensKindAttributes]{}, attributeShapeOf[InteractionAttributes]{},
	attributeShapeOf[PriorityAttributes]{}, attributeShapeOf[StepAttributes]{}, attributeShapeOf[PlanAttributes]{},
}

// AttributeStructsDeclaring answers how many of this package's attribute structs declare supertag
// (storeAttributeShapes): one for a supertag ReadAnyNode decodes, none for one it refuses.
func AttributeStructsDeclaring(supertag string) int {
	count := 0
	for _, shape := range storeAttributeShapes {
		if shape.declares(supertag) {
			count++
		}
	}
	return count
}

// shapePick answers the shape a read decodes the attributes of a node of supertag through, or
// refuses the node: pickShapeOf for a read of one struct's attributes, pickStoreShape for a read
// of a node of any supertag.
type shapePick func(supertag string) (attributeShape, error)

// pickShapeOf is A's shape, for a supertag A declares.
func pickShapeOf[A Attributes](supertag string) (attributeShape, error) {
	shape := attributeShapeOf[A]{}
	if !shape.declares(supertag) {
		var undeclared A
		return nil, fmt.Errorf("%T does not declare supertag %q", undeclared, supertag)
	}
	return shape, nil
}

// pickStoreShape is the shape of the struct of this package that declares supertag
// (storeAttributeShapes).
func pickStoreShape(supertag string) (attributeShape, error) {
	for _, shape := range storeAttributeShapes {
		if shape.declares(supertag) {
			return shape, nil
		}
	}
	return nil, fmt.Errorf("no attribute struct of graphstore declares supertag %q", supertag)
}

// decodeNodeAttributes decodes the attributes column of a node of supertag through the shape pick
// answers for it: the one decode of every node read.
func decodeNodeAttributes(pick shapePick, supertag string, raw []byte, allowUnknown bool) (Attributes, error) {
	shape, err := pick(supertag)
	if err != nil {
		return nil, err
	}
	return shape.decode(raw, allowUnknown)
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

// carriedValues is each attribute the row of a node of supertag holds of attributes, by name: the
// object encodeAttributes writes of them, each value the string JSON reads back. A value that is
// no string is refused.
func carriedValues(supertag string, attributes Attributes) (map[string]string, error) {
	encoded, err := encodeAttributes(supertag, attributes)
	if err != nil {
		return nil, err
	}
	var carried map[string]string
	if err := json.Unmarshal(encoded, &carried); err != nil {
		return nil, err
	}
	return carried, nil
}
