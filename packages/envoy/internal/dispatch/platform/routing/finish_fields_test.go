package routing

import (
	"reflect"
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
	Guest     string       `json:"guest"`
	guest     *nullOwner   //nolint:unused // The pass has to skip it.
	Lists     []*nullOwner `json:"lists"`
	*NullHead
}

// TestThePassReadsTheGoField holds what FinishSchemas reads of a field to each form of it. A pointer
// and a map can be null where encoding/json writes them empty, and the tag nullable:"false" says that
// the server never does. A pointer to a number has no format but the one that its tag gives. An
// embedded pointer has no member of its own, and neither has a field that is not exported.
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
			"lead": {"anyOf": [{"$ref": "#/components/schemas/NullOwner"}, {"type": "null"}]}
		}`)
	}
}

type enumForms struct {
	State  *string  `json:"state" enum:"open,closed"`
	Always string   `json:"always" enum:"a,b"`
	Kinds  []string `json:"kinds" enum:"x,y"`
	Listed *string  `json:"listed" enum:"p,q"`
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
		"listed": {"type": ["string", "null"], "enum": ["p", "q", null]}
	}`)
}
