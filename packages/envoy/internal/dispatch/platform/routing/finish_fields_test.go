package routing

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"

	"github.com/danielgtaylor/huma/v2"
)

type nullOwner struct {
	Name string `json:"name"`
}

type NullHead struct {
	Lead *nullOwner `json:"lead"`
}

type nullProvided struct{}

func (nullProvided) Schema(huma.Registry) *huma.Schema { return &huma.Schema{Type: huma.TypeString} }

type nullUnion struct{}

func (nullUnion) Schema(huma.Registry) *huma.Schema {
	return &huma.Schema{OneOf: []*huma.Schema{{Type: huma.TypeString}, {Type: huma.TypeBoolean}}}
}

type nullAnything struct{}

func (nullAnything) Schema(huma.Registry) *huma.Schema { return &huma.Schema{} }

type nullEpoch int64

func (nullEpoch) Schema(huma.Registry) *huma.Schema {
	return &huma.Schema{Type: huma.TypeInteger, Format: "epoch"}
}

type statedTree json.RawMessage

func (statedTree) JSONSchemaBytes() ([]byte, error) {
	return []byte(`{"type": "object", "properties": {"type": {"type": "string"}}, "required": ["type"], "additionalProperties": true, "description": "a node"}`), nil
}

func (statedTree) InlineJSONSchema() {}

type statedScope struct{ Named bool }

func (statedScope) JSONSchemaBytes() ([]byte, error) {
	return []byte(`{"type": ["string", "null"]}`), nil
}

func (statedScope) InlineJSONSchema() {}

type statedChoice json.RawMessage

func (statedChoice) JSONSchemaBytes() ([]byte, error) {
	return []byte(`{"anyOf":[{"type":"string"},{"type":"array","items":{"type":"string"},"minItems":1}],"description":"one value or the values an edit may replace"}`), nil
}

func (statedChoice) InlineJSONSchema() {}

type nullForms struct {
	Plain     *nullOwner     `json:"plain"`
	Noted     *nullOwner     `json:"noted" doc:"who holds it"`
	Omitted   *nullOwner     `json:"omitted,omitempty"`
	Zeroed    *nullOwner     `json:"zeroed,omitzero"`
	Kept      *nullOwner     `json:"kept" nullable:"false"`
	Value     nullOwner      `json:"value"`
	Counts    map[string]int `json:"counts"`
	Sparse    map[string]int `json:"sparse,omitempty"`
	Lazy      map[string]int `json:"lazy,omitzero"`
	Full      map[string]int `json:"full" nullable:"false"`
	Provided  *nullProvided  `json:"provided"`
	Count     *int           `json:"count"`
	Skipped   *int           `json:"skipped,omitempty"`
	Unset     *int           `json:"unset,omitzero"`
	Counted   *int           `json:"counted" nullable:"false"`
	Wide      *int64         `json:"wide"`
	Ratio     *float64       `json:"ratio,omitempty"`
	Stamped   *int64         `json:"stamped" format:"int64"`
	ValueWide int64          `json:"value_wide"`
	Own       *nullEpoch     `json:"own"`
	Union     *nullUnion     `json:"union"`
	Anything  *nullAnything  `json:"anything"`
	Unnamed   *nullOwner
	Guest     string `json:"guest"`
	guest     *nullOwner
	Lists     []*nullOwner           `json:"lists"`
	Tags      []string               `json:"tags,omitempty"`
	Ranks     []int                  `json:"ranks,omitzero"`
	Owners    *[]string              `json:"owners"`
	Blank     *string                `json:"blank,omitzero"`
	Cleared   *string                `json:"cleared,omitempty" nullable:"true"`
	Emptied   []string               `json:"emptied,omitempty" nullable:"true"`
	Handed    *nullOwner             `json:"handed,omitempty" ornull:"true"`
	Choice    *statedChoice          `json:"choice"`
	Tree      statedTree             `json:"tree,omitempty"`
	Trees     []statedTree           `json:"trees,omitempty"`
	Grown     map[string]*statedTree `json:"grown,omitempty"`
	Scope     statedScope            `json:"scope,omitzero"`
	Told      *nullOwner             `json:"told" description:"who was told"`
	*NullHead
}

type PointerBase struct {
	Base string `json:"base"`
}

type NullTail struct {
	Tail string `json:"tail" required:"true"`
}

type pointerMembers struct {
	PointerBase
	*NullHead
	*NullTail
	Own string `json:"own"`
}

type ValueBase struct {
	Value string `json:"base"`
}

type coveredPointers struct {
	*PointerBase `json:"held"`
	*NullTail
	ValueBase
	Cover string `json:"tail"`
}

type TitledBase struct {
	Title string `json:"title"`
}

type hiddenField struct {
	title string
	*TitledBase
	Own string `json:"own"`
}

// TestNoMemberOfAnEmbeddedPointerIsRequired: encoding/json leaves it out where the pointer is nil. A request
// body still requires the one that its tag names, and an answer the one that covers it: a field of the
// object itself with the same name. An embedded pointer with a name is a member as any other, and holds
// the members of its struct inside. A field that is not exported is no member and covers none.
func TestNoMemberOfAnEmbeddedPointerIsRequired(t *testing.T) {
	t.Parallel()
	plain := reflect.TypeFor[pointerMembers]()
	for name, c := range map[string]struct {
		of   reflect.Type
		sets SchemaSets
		want []string
	}{
		"an answer":             {plain, SchemaSets{}, []string{"base", "own"}},
		"a request body":        {plain, SchemaSets{Requests: []reflect.Type{plain}}, []string{"tail"}},
		"an answer that covers": {reflect.TypeFor[coveredPointers](), SchemaSets{}, []string{"base", "held", "tail"}},
		"an answer that hides":  {reflect.TypeOf(hiddenField{title: "own"}), SchemaSets{}, []string{"own"}},
	} {
		registry := NewRegistry(nil)
		registry.Schema(c.of, true, "")
		FinishSchemas(registry, 2, c.sets)
		got := slices.Sorted(slices.Values(registry.Map()[SchemaName(c.of)].Required))
		if !slices.Equal(got, c.want) {
			t.Errorf("%s requires %v, want %v", name, got, c.want)
		}
	}
}

// TestThePassReadsTheGoField holds what FinishSchemas reads of a field to each form of it. A pointer,
// a map and a list can be null where encoding/json writes them empty, the tag nullable:"false"
// says that the server never does, and nullable:"true" that it does though the field is left out
// when it is empty, as ornull:"true" says of a pointer to an object. A pointer to a number has no format but the one that its tag gives. An embedded
// pointer has no member of its own, and neither has a field that is not exported. A type that states
// its schema in place keeps it, also in a list and in a map, and is no component, and the tag description
// gives a text as doc does.
func TestThePassReadsTheGoField(t *testing.T) {
	t.Parallel()
	for _, version := range []int{1, 2} {
		registry := NewRegistry(nil)
		registry.Schema(reflect.TypeFor[nullForms](), true, "")
		FinishSchemas(registry, version, SchemaSets{})
		requireJSON(t, "the members", component(t, registry, "NullForms")["properties"], `{
			"plain": {"anyOf": [{"$ref": "#/components/schemas/NullOwner"}, {"type": "null"}]},
			"noted": {"description": "who holds it", "anyOf": [{"$ref": "#/components/schemas/NullOwner"}, {"type": "null"}]},
			"omitted": {"$ref": "#/components/schemas/NullOwner"},
			"zeroed": {"$ref": "#/components/schemas/NullOwner"},
			"kept": {"$ref": "#/components/schemas/NullOwner"},
			"value": {"$ref": "#/components/schemas/NullOwner"},
			"counts": {"type": ["object", "null"], "additionalProperties": {"type": "integer"}},
			"sparse": {"type": "object", "additionalProperties": {"type": "integer"}},
			"lazy": {"type": "object", "additionalProperties": {"type": "integer"}},
			"full": {"type": "object", "additionalProperties": {"type": "integer"}},
			"provided": {"type": ["string", "null"]},
			"count": {"type": ["integer", "null"]},
			"skipped": {"type": "integer"},
			"unset": {"type": "integer"},
			"counted": {"type": "integer"},
			"wide": {"type": ["integer", "null"]},
			"ratio": {"type": "number"},
			"stamped": {"type": ["integer", "null"], "format": "int64"},
			"value_wide": {"type": "integer", "format": "int64"},
			"own": {"type": ["integer", "null"], "format": "epoch"},
			"union": {"anyOf": [{"oneOf": [{"type": "string"}, {"type": "boolean"}]}, {"type": "null"}]},
			"anything": {},
			"Unnamed": {"anyOf": [{"$ref": "#/components/schemas/NullOwner"}, {"type": "null"}]},
			"guest": {"type": "string"},
			"lists": {"type": ["array", "null"], "items": {"$ref": "#/components/schemas/NullOwner"}},
			"tags": {"type": "array", "items": {"type": "string"}},
			"ranks": {"type": "array", "items": {"type": "integer"}},
			"owners": {"type": ["array", "null"], "items": {"type": "string"}},
			"blank": {"type": "string"},
			"cleared": {"type": ["string", "null"]},
			"emptied": {"type": ["array", "null"], "items": {"type": "string"}},
			"handed": {"anyOf": [{"$ref": "#/components/schemas/NullOwner"}, {"type": "null"}]},
			"choice": {"anyOf": [{"anyOf": [{"type": "string"}, {"type": "array", "items": {"type": "string"}, "minItems": 1}], "description": "one value or the values an edit may replace"}, {"type": "null"}]},
			"tree": {"type": "object", "properties": {"type": {"type": "string"}}, "required": ["type"], "additionalProperties": true, "description": "a node"},
			"trees": {"type": "array", "items": {"type": "object", "properties": {"type": {"type": "string"}}, "required": ["type"], "additionalProperties": true, "description": "a node"}},
			"grown": {"type": "object", "additionalProperties": {"type": "object", "properties": {"type": {"type": "string"}}, "required": ["type"], "additionalProperties": true, "description": "a node"}},
			"scope": {"type": ["string", "null"]},
			"told": {"description": "who was told", "anyOf": [{"$ref": "#/components/schemas/NullOwner"}, {"type": "null"}]},
			"lead": {"anyOf": [{"$ref": "#/components/schemas/NullOwner"}, {"type": "null"}]}
		}`)
		if registry.Map()["StatedScope"] != nil {
			t.Errorf("/api/v%d: a struct that states its schema in place is a component too: %v", version, names(registry))
		}
	}
}

type enumForms struct {
	State  *string  `json:"state" enum:"open,closed"`
	Always string   `json:"always" enum:"a,b"`
	Kinds  []string `json:"kinds" enum:"x,y"`
	Listed *string  `json:"listed" enum:"p,q"`
	Hours  *int     `json:"hours" enum:"1,2,24"`
	Grits  []int    `json:"grits,omitempty" enum:"80,120"`
}

func (enumForms) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema {
	s.Properties["listed"].Enum = append(s.Properties["listed"].Enum, nil)
	return s
}

func TestAnEnumThatCanBeNullListsNull(t *testing.T) {
	t.Parallel()
	registry := NewRegistry(nil)
	registry.Schema(reflect.TypeFor[enumForms](), true, "")
	FinishSchemas(registry, 1, SchemaSets{})
	requireJSON(t, "the members", component(t, registry, "EnumForms")["properties"], `{
		"state": {"type": ["string", "null"], "enum": ["open", "closed", null]},
		"always": {"type": "string", "enum": ["a", "b"]},
		"kinds": {"type": ["array", "null"], "items": {"type": "string", "enum": ["x", "y"]}},
		"listed": {"type": ["string", "null"], "enum": ["p", "q", null]},
		"hours": {"type": ["integer", "null"], "enum": [1, 2, 24, null]},
		"grits": {"type": "array", "items": {"type": "integer", "enum": [80, 120]}}
	}`)
}

type closedForms struct {
	Needed  *string  `json:"needed" closedset:"finish_fields_test,v1" required:"true"`
	Patched *string  `json:"patched" closedset:"finish_fields_test,v1"`
	Kinds   []string `json:"kinds,omitempty" closedset:"finish_fields_test,v1"`
	Later   *string  `json:"later" closedset:"finish_fields_test"`
}

func TestAClosedSetIsListedWithNullOnlyWhereTheFieldIsNotRequired(t *testing.T) {
	ClosedSets["finish_fields_test"] = []string{"a", "b"}
	t.Cleanup(func() { delete(ClosedSets, "finish_fields_test") })
	for version, later := range map[int]string{1: `{"type": ["string", "null"]}`, 2: `{"type": ["string", "null"], "enum": ["a", "b", null]}`} {
		registry := NewRegistry(nil)
		registry.Schema(reflect.TypeFor[closedForms](), true, "")
		FinishSchemas(registry, version, SchemaSets{})
		requireJSON(t, "the members", component(t, registry, "ClosedForms")["properties"], `{
			"needed": {"type": "string", "enum": ["a", "b"]},
			"patched": {"type": ["string", "null"], "enum": ["a", "b", null]},
			"kinds": {"type": "array", "items": {"type": "string", "enum": ["a", "b"]}},
			"later": `+later+`
		}`)
	}
}

type bytesForms struct {
	Content []byte            `json:"content"`
	Held    *[]byte           `json:"held"`
	Pages   [][]byte          `json:"pages"`
	ByName  map[string][]byte `json:"by_name,omitempty"`
	Tagged  []byte            `json:"tagged" format:"byte"`
}

// TestBytesHaveOneFormat holds bytes in each place to the document's form, which has no
// contentEncoding. ClientShapeDiff does not read that keyword, so no comparison would name one left over.
func TestBytesHaveOneFormat(t *testing.T) {
	t.Parallel()
	registry := NewRegistry(nil)
	registry.Schema(reflect.TypeFor[bytesForms](), true, "")
	FinishSchemas(registry, 1, SchemaSets{})
	requireJSON(t, "the members", component(t, registry, "BytesForms")["properties"], `{
		"content": {"type": "string", "format": "base64"},
		"held": {"type": ["string", "null"], "format": "base64"},
		"pages": {"type": ["array", "null"], "items": {"type": "string", "format": "base64"}},
		"by_name": {"type": "object", "additionalProperties": {"type": "string", "format": "base64"}},
		"tagged": {"type": "string", "format": "byte"}
	}`)
}

type listForms struct {
	Omitted []int           `json:"omitted,omitempty"`
	Zeroed  []int           `json:"zeroed,omitzero"`
	Always  []int           `json:"always"`
	Raw     json.RawMessage `json:"raw,omitempty"`
	Bytes   []byte          `json:"bytes,omitempty"`
}

// TestAListIsNullOnlyWhereItsEncodingWritesNull holds each form of a list to what encoding/json
// writes for one that is nil and for one that is empty. Raw JSON and bytes are no lists in a schema.
func TestAListIsNullOnlyWhereItsEncodingWritesNull(t *testing.T) {
	t.Parallel()
	for want, value := range map[string]listForms{
		`{"always":null}`:           {},
		`{"zeroed":[],"always":[]}`: {Omitted: []int{}, Zeroed: []int{}, Always: []int{}},
	} {
		if written, err := json.Marshal(value); err != nil || string(written) != want {
			t.Errorf("%#v is written as %s, %v, want %s", value, written, err, want)
		}
	}
	registry := NewRegistry(nil)
	registry.Schema(reflect.TypeFor[listForms](), true, "")
	FinishSchemas(registry, 2, SchemaSets{})
	requireJSON(t, "the members", component(t, registry, "ListForms")["properties"], `{
		"omitted": {"type": "array", "items": {"type": "integer"}},
		"zeroed": {"type": "array", "items": {"type": "integer"}},
		"always": {"type": ["array", "null"], "items": {"type": "integer"}},
		"raw": {},
		"bytes": {"type": "string", "format": "base64"}
	}`)
}

type unnamedForms struct {
	Mentions []struct {
		Target string `json:"target"`
	} `json:"mentions"`
	Suggestion *struct {
		Inner struct {
			Owner *nullOwner `json:"owner"`
		} `json:"inner" doc:"who writes it"`
		Text *string `json:"text"`
	} `json:"suggestion" doc:"what to write"`
	Empty *struct{} `json:"empty"`
	Tally []struct {
		Count int `json:"count"`
	} `json:"tally,omitempty"`
	Again []struct {
		Count int `json:"count"`
	} `json:"again,omitempty"`
	ByKey map[string]struct {
		Count int `json:"count"`
	} `json:"by_key,omitempty"`
}

// TestAStructWithNoNameIsStatedInPlace holds each way to hold one to the document's form.
// Huma's own name for the element of a list is the same for each list.
func TestAStructWithNoNameIsStatedInPlace(t *testing.T) {
	t.Parallel()
	for version, closed := range map[int]string{1: "", 2: `"additionalProperties": false,`} {
		registry := NewRegistry(nil)
		registry.Schema(reflect.TypeFor[unnamedForms](), true, "")
		FinishSchemas(registry, version, SchemaSets{})
		if named := slices.DeleteFunc(names(registry), IsUnnamed); !slices.Equal(named, []string{"NullOwner", "UnnamedForms"}) {
			t.Errorf("the /api/v%d document's components are %q, want the named types alone", version, named)
		}
		counted := `{` + closed + ` "type": "object", "required": ["count"], "properties": {"count": {"type": "integer"}}}`
		requireJSON(t, "the members", component(t, registry, "UnnamedForms")["properties"], `{
			"mentions": {"type": ["array", "null"], "items": {`+closed+` "type": "object", "required": ["target"], "properties": {"target": {"type": "string"}}}},
			"suggestion": {`+closed+` "type": ["object", "null"], "description": "what to write", "required": ["inner", "text"], "properties": {
				"text": {"type": ["string", "null"]},
				"inner": {`+closed+` "type": "object", "description": "who writes it", "required": ["owner"], "properties": {
					"owner": {"anyOf": [{"$ref": "#/components/schemas/NullOwner"}, {"type": "null"}]}}}}},
			"empty": {`+closed+` "type": ["object", "null"]},
			"tally": {"type": "array", "items": `+counted+`},
			"again": {"type": "array", "items": `+counted+`},
			"by_key": {"type": "object", "additionalProperties": `+counted+`}
		}`)
	}
}
