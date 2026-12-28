package routing

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
)

type lowerThing struct {
	A string `json:"a"`
}

type overriddenThing struct {
	A string `json:"a"`
}

type methodNamed struct {
	A string `json:"a"`
}

func (methodNamed) SchemaName() (string, reflect.Type) {
	return "NamedByItsMethod", reflect.TypeFor[methodNamed]()
}

type pair[A, B any] struct {
	First  A `json:"first"`
	Second B `json:"second"`
}

type ProxiedValue struct {
	A string `json:"a"`
}

type proxiedValueProxy struct {
	ProxiedValue
}

type namesHolder struct {
	Lower      lowerThing                    `json:"lower"`
	Overridden overriddenThing               `json:"overridden"`
	Method     methodNamed                   `json:"method"`
	Pair       pair[lowerThing, methodNamed] `json:"pair"`
	Proxied    ProxiedValue                  `json:"proxied"`
}

type clashA struct {
	A string `json:"a"`
}

type clashB struct {
	B string `json:"b"`
}

type clashHolder struct {
	A clashA `json:"a"`
	B clashB `json:"b"`
}

type formats struct {
	Count   int       `json:"count"`
	Wide    int64     `json:"wide"`
	Narrow  int32     `json:"narrow"`
	Ratio   float32   `json:"ratio"`
	Precise float64   `json:"precise"`
	Maybe   *int64    `json:"maybe"`
	Size    uint      `json:"size"`
	Data    []byte    `json:"data"`
	At      time.Time `json:"at"`
}

func (formats) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema {
	for _, name := range []string{"maybe", "size"} {
		s.Properties[name].Format = ""
	}
	s.Properties["data"].ContentEncoding = ""
	s.Properties["data"].Format = "base64"
	return s
}

type level int

// integers holds each form of an integer member. The old emitter gives a format to a sized integer
// that is no pointer, and null to a pointer and to a defined integer type.
type integers struct {
	Plain     int    `json:"plain"`
	Maybe     *int   `json:"maybe" nullable:"true"`
	Omitted   *int   `json:"omitted,omitempty"`
	List      []int  `json:"list"`
	Wide      int64  `json:"wide"`
	MaybeWide *int64 `json:"maybe_wide"`
	Level     level  `json:"level"`
}

func (integers) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema {
	s.Properties["maybe_wide"].Format = ""
	s.Properties["level"].Format, s.Properties["level"].Nullable = "", true
	return s
}

type nulls struct {
	Note   *string           `json:"note"`
	When   *time.Time        `json:"when"`
	Tags   []string          `json:"tags"`
	Kept   []string          `json:"kept,omitempty" nullable:"false"`
	Labels map[string]string `json:"labels"`
	Ref    *lowerThing       `json:"ref"`
	State  *string           `json:"state" enum:"open,closed"`
}

func (nulls) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema {
	s.Properties["labels"].Nullable = true
	s.Properties["ref"] = &huma.Schema{AnyOf: []*huma.Schema{s.Properties["ref"], {Type: huma.TypeNull}}}
	s.Properties["state"].Enum = append(s.Properties["state"].Enum, nil)
	return s
}

type answerRequired struct {
	A string `json:"a"`
	B string `json:"b,omitempty"`
	C string `json:"c,omitzero"`
	D string `json:"d,omitempty" required:"true"`
}

type bodyRequired struct {
	A string `json:"a"`
	B string `json:"b" required:"true"`
	C string `json:"c,omitempty"`
}

type EmbeddedPart struct {
	Inner string `json:"inner"`
}

type withEmbeddedPointer struct {
	*EmbeddedPart
	Own string `json:"own"`
}

func (withEmbeddedPointer) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema {
	s.Required = slices.DeleteFunc(s.Required, func(name string) bool { return name == "inner" })
	return s
}

type requiredHolder struct {
	Answer   answerRequired      `json:"answer"`
	Body     bodyRequired        `json:"body"`
	Embedded withEmbeddedPointer `json:"embedded"`
}

type unexportedPart struct {
	Hidden string `json:"hidden"`
}

type walksUnexported struct {
	unexportedPart
	Name string `json:"name"`
}

func (walksUnexported) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema {
	s.Properties["hidden"] = &huma.Schema{Type: huma.TypeString}
	s.Required = append(s.Required, "hidden")
	return s
}

type ShadowedPart struct {
	Title string `json:"title"`
	Other string `json:"other"`
}

type shadowsByJSONName struct {
	Heading int `json:"title"`
	ShadowedPart
}

func (shadowsByJSONName) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema {
	s.Properties["title"] = &huma.Schema{Type: huma.TypeInteger}
	return s
}

type fieldsHolder struct {
	Unexported walksUnexported   `json:"unexported"`
	Shadowed   shadowsByJSONName `json:"shadowed"`
}

type requestPart struct {
	A      string     `json:"a"`
	Shared sharedPart `json:"shared"`
}

type sharedPart struct {
	B string `json:"b"`
}

type answerPart struct {
	A      string     `json:"a"`
	Shared sharedPart `json:"shared"`
}

type closedHolder struct {
	Request requestPart           `json:"request"`
	Answer  answerPart            `json:"answer"`
	ByName  map[string]answerPart `json:"by_name"`
}

type described struct {
	Note string `json:"note" description:"A note the writer leaves."`
}

func (described) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema {
	s.Properties["note"].Description = "A note the writer leaves."
	return s
}

type describedRecipients struct {
	People []string `json:"people"`
}

func (describedRecipients) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema {
	s.Description = WriteRecipientAnswerDescription
	return s
}

type rawField struct {
	Body json.RawMessage  `json:"body"`
	Note *json.RawMessage `json:"note"`
}

func (rawField) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema {
	s.Properties["body"] = &huma.Schema{Type: huma.TypeObject, Properties: map[string]*huma.Schema{"text": {Type: huma.TypeString}}}
	s.Properties["note"] = &huma.Schema{AnyOf: []*huma.Schema{{Type: huma.TypeString}, {Type: huma.TypeNull}}}
	return s
}

type inlineSchema struct{}

func (inlineSchema) Schema(huma.Registry) *huma.Schema {
	return &huma.Schema{Type: huma.TypeString, Enum: []any{"left", "right"}}
}

type twoTyped struct {
	Value any `json:"value"`
}

func (twoTyped) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema {
	s.Properties["value"] = &huma.Schema{Extensions: map[string]any{"type": []string{"string", "integer"}}}
	return s
}

type selfDescribingHolder struct {
	Inline inlineSchema `json:"inline"`
	Value  twoTyped     `json:"value"`
}

type unionArmA struct {
	Kind string `json:"kind"`
	A    string `json:"a"`
}

type unionArmB struct {
	Kind string `json:"kind"`
	B    string `json:"b"`
}

type itemUnion struct {
	Kind string `json:"kind"`
}

func (itemUnion) TransformSchema(r huma.Registry, s *huma.Schema) *huma.Schema {
	arms := []UnionArm{
		{Ref: map[string]any{"$ref": r.Schema(reflect.TypeFor[unionArmA](), true, "").Ref}, Picks: []string{"a", "first"}},
		{Ref: map[string]any{"$ref": r.Schema(reflect.TypeFor[unionArmB](), true, "").Ref}, Picks: []string{"b"}},
	}
	encoded, err := json.Marshal(KeyedMembers(arms, "kind"))
	if err != nil {
		panic(err)
	}
	if err := json.Unmarshal(encoded, &s.OneOf); err != nil {
		panic(err)
	}
	return s
}

type recipientList struct {
	People []string `json:"people" nullable:"false"`
}

type reportsRecipients struct {
	ID string `json:"id"`
}

type advisedPayload struct {
	ID string `json:"id"`
}

type advisedAdvice struct {
	Hint string `json:"hint"`
}

func TestTheRegistryKeepsTodaysSchemaRules(t *testing.T) {
	t.Run("Names", func(t *testing.T) {
		registry := NewRegistry(map[reflect.Type]string{reflect.TypeFor[overriddenThing](): "OverriddenName"})
		Alias(registry, reflect.TypeFor[ProxiedValue](), reflect.TypeFor[proxiedValueProxy](), "ProxiedThing")
		registry.Schema(reflect.TypeFor[namesHolder](), true, "")
		for _, name := range []string{"LowerThing", "OverriddenName", "NamedByItsMethod", "PairOfLowerThingMethodNamed", "ProxiedThing", "NamesHolder"} {
			component(t, registry, name)
		}
		requireJSON(t, "the proxied field", property(t, registry, "NamesHolder", "proxied"), `{"$ref": "#/components/schemas/ProxiedThing"}`)
		if len(registry.Map()) != 6 {
			t.Errorf("the registry holds %v, want the six names alone", names(registry))
		}
	})

	t.Run("Name clash", func(t *testing.T) {
		registry := NewRegistry(map[reflect.Type]string{reflect.TypeFor[clashA](): "Same", reflect.TypeFor[clashB](): "Same"})
		refusal := func() (refusal any) {
			defer func() { refusal = recover() }()
			registry.Schema(reflect.TypeFor[clashHolder](), true, "")
			return nil
		}()
		message := fmt.Sprint(refusal)
		for _, part := range []string{"Same", "routing.clashA", "routing.clashB"} {
			if !strings.Contains(message, part) {
				t.Errorf("two types under one name refused with %q, want it to name %s", message, part)
			}
		}
		if strings.Contains(message, "duplicate name") {
			t.Errorf("the refusal %q is Huma's own, want the namer's before it", message)
		}
	})

	t.Run("Formats", func(t *testing.T) {
		registry := NewRegistry(nil)
		registry.Schema(reflect.TypeFor[formats](), true, "")
		requireJSON(t, "the formats", component(t, registry, "Formats")["properties"], `{
			"count": {"type": "integer"},
			"wide": {"type": "integer", "format": "int64"},
			"narrow": {"type": "integer", "format": "int32"},
			"ratio": {"type": "number", "format": "float"},
			"precise": {"type": "number", "format": "double"},
			"maybe": {"type": ["integer", "null"]},
			"size": {"type": "integer", "minimum": 0},
			"data": {"type": "string", "format": "base64"},
			"at": {"type": "string", "format": "date-time"}
		}`)
	})

	t.Run("Integers", func(t *testing.T) {
		registry := NewRegistry(nil)
		registry.Schema(reflect.TypeFor[integers](), true, "")
		requireJSON(t, "the integers", component(t, registry, "Integers")["properties"], `{
			"plain": {"type": "integer"},
			"maybe": {"type": ["integer", "null"]},
			"omitted": {"type": "integer"},
			"list": {"type": ["array", "null"], "items": {"type": "integer"}},
			"wide": {"type": "integer", "format": "int64"},
			"maybe_wide": {"type": ["integer", "null"]},
			"level": {"type": ["integer", "null"]}
		}`)
	})

	t.Run("Null", func(t *testing.T) {
		registry := NewRegistry(nil)
		registry.Schema(reflect.TypeFor[nulls](), true, "")
		requireJSON(t, "the nullable members", component(t, registry, "Nulls")["properties"], `{
			"note": {"type": ["string", "null"]},
			"when": {"type": ["string", "null"], "format": "date-time"},
			"tags": {"type": ["array", "null"], "items": {"type": "string"}},
			"kept": {"type": "array", "items": {"type": "string"}},
			"labels": {"type": ["object", "null"], "additionalProperties": {"type": "string"}},
			"ref": {"anyOf": [{"$ref": "#/components/schemas/LowerThing"}, {"type": "null"}]},
			"state": {"type": ["string", "null"], "enum": ["open", "closed", null]}
		}`)
	})

	t.Run("Required", func(t *testing.T) {
		registry := NewRegistry(nil)
		registry.Schema(reflect.TypeFor[requiredHolder](), true, "")
		FinishSchemas(registry, 2, SchemaSets{Requests: []reflect.Type{reflect.TypeFor[bodyRequired]()}, RequestOnly: []reflect.Type{reflect.TypeFor[bodyRequired]()}})
		requireJSON(t, "an answer's required members", component(t, registry, "AnswerRequired")["required"], `["a", "d"]`)
		requireJSON(t, "a request body's required members", component(t, registry, "BodyRequired")["required"], `["b"]`)
		requireJSON(t, "the members beside an embedded pointer", component(t, registry, "WithEmbeddedPointer")["required"], `["own"]`)
	})

	t.Run("Fields", func(t *testing.T) {
		registry := NewRegistry(nil)
		registry.Schema(reflect.TypeFor[fieldsHolder](), true, "")
		requireJSON(t, "an unexported embedded struct's members", component(t, registry, "WalksUnexported")["properties"],
			`{"name": {"type": "string"}, "hidden": {"type": "string"}}`)
		requireJSON(t, "a member shadowed by its JSON name", component(t, registry, "ShadowsByJSONName")["properties"],
			`{"title": {"type": "integer"}, "other": {"type": "string"}}`)
	})

	t.Run("Closed objects", func(t *testing.T) {
		for _, version := range []int{1, 2} {
			registry := NewRegistry(nil)
			registry.Schema(reflect.TypeFor[closedHolder](), true, "")
			FinishSchemas(registry, version, SchemaSets{
				Requests:    []reflect.Type{reflect.TypeFor[requestPart](), reflect.TypeFor[sharedPart]()},
				RequestOnly: []reflect.Type{reflect.TypeFor[requestPart]()},
			})
			want := map[string]any{"RequestPart": nil, "SharedPart": nil, "AnswerPart": nil, "ClosedHolder": nil}
			if version == 2 {
				want["AnswerPart"], want["ClosedHolder"] = false, false
			}
			for name, closed := range want {
				got, keyed := component(t, registry, name)["additionalProperties"]
				if keyed != (closed != nil) || keyed && got != closed {
					t.Errorf("/api/v%d: %s's additionalProperties is %v (keyed %t), want %v", version, name, got, keyed, closed)
				}
			}
			requireJSON(t, "a map's value", property(t, registry, "ClosedHolder", "by_name")["additionalProperties"],
				`{"$ref": "#/components/schemas/AnswerPart"}`)
		}
	})

	t.Run("Descriptions", func(t *testing.T) {
		registry := NewRegistry(nil)
		registry.Schema(reflect.TypeFor[described](), true, "")
		registry.Schema(reflect.TypeFor[describedRecipients](), true, "")
		requireJSON(t, "a member's description", property(t, registry, "Described", "note"),
			`{"type": "string", "description": "A note the writer leaves."}`)
		if got := component(t, registry, "DescribedRecipients")["description"]; got != WriteRecipientAnswerDescription {
			t.Errorf("the recipients' description is %q, want WriteRecipientAnswerDescription", got)
		}
	})

	t.Run("Raw fields", func(t *testing.T) {
		registry := NewRegistry(nil)
		registry.Schema(reflect.TypeFor[rawField](), true, "")
		requireJSON(t, "the raw members", component(t, registry, "RawField")["properties"], `{
			"body": {"type": "object", "properties": {"text": {"type": "string"}}},
			"note": {"anyOf": [{"type": "string"}, {"type": "null"}]}
		}`)
	})

	t.Run("Self-describing types", func(t *testing.T) {
		registry := NewRegistry(nil)
		registry.Schema(reflect.TypeFor[selfDescribingHolder](), true, "")
		requireJSON(t, "an inline schema", property(t, registry, "SelfDescribingHolder", "inline"), `{"type": "string", "enum": ["left", "right"]}`)
		if _, component := registry.Map()["InlineSchema"]; component {
			t.Errorf("a type that describes itself inline is a component too: %v", names(registry))
		}
		requireJSON(t, "a value of two types", property(t, registry, "TwoTyped", "value"), `{"type": ["string", "integer"]}`)
	})

	t.Run("Item union", func(t *testing.T) {
		registry := NewRegistry(nil)
		registry.Schema(reflect.TypeFor[itemUnion](), true, "")
		requireJSON(t, "the union's arms", component(t, registry, "ItemUnion")["oneOf"], `[
			{"allOf": [{"$ref": "#/components/schemas/UnionArmA"}, {"type": "object", "required": ["kind"], "properties": {"kind": {"enum": ["a", "first"]}}}]},
			{"allOf": [{"$ref": "#/components/schemas/UnionArmB"}, {"type": "object", "required": ["kind"], "properties": {"kind": {"enum": ["b"]}}}]}
		]`)
	})

	t.Run("write_recipients", func(t *testing.T) {
		registry := NewRegistry(nil)
		registry.Schema(reflect.TypeFor[reportsRecipients](), true, "")
		FinishSchemas(registry, 2, SchemaSets{Recipients: []reflect.Type{reflect.TypeFor[reportsRecipients]()}, WriteRecipients: reflect.TypeFor[recipientList]()})
		answer := component(t, registry, "ReportsRecipients")
		requireJSON(t, "the answer's members", answer["properties"],
			`{"id": {"type": "string"}, "write_recipients": {"$ref": "#/components/schemas/RecipientList"}}`)
		requireJSON(t, "the answer's required members", answer["required"], `["id"]`)
		requireJSON(t, "the recipients", component(t, registry, "RecipientList")["properties"], `{"people": {"type": "array", "items": {"type": "string"}}}`)
	})

	t.Run("Advised answer", func(t *testing.T) {
		registry := NewRegistry(nil)
		registry.Schema(reflect.TypeFor[advisedPayload](), true, "")
		advice := map[string]any{"$ref": registry.Schema(reflect.TypeFor[advisedAdvice](), true, "").Ref}
		if name := AdvisedName("AdvisedPayload", []string{"AdvisedAdvice"}); name != "AdvisedPayloadWithAdvisedAdvice" {
			t.Errorf("the advised answer's name is %s, want AdvisedPayloadWithAdvisedAdvice", name)
		}
		advised, err := AdvisedV2(component(t, registry, "AdvisedPayload"), AdviceSchema([]map[string]any{advice}))
		if err != nil {
			t.Fatal(err)
		}
		requireJSON(t, "the /api/v2 advised answer", advised["properties"],
			`{"id": {"type": "string"}, "advice": {"$ref": "#/components/schemas/AdvisedAdvice"}}`)
		requireJSON(t, "the /api/v1 advised answer", AdvisedV1(map[string]any{"$ref": "#/components/schemas/AdvisedPayload"}, advice), `{"allOf": [
			{"$ref": "#/components/schemas/AdvisedPayload"},
			{"type": "object", "properties": {"advice": {"$ref": "#/components/schemas/AdvisedAdvice"}}}
		]}`)
	})
}

func component(t *testing.T, registry huma.Registry, name string) map[string]any {
	t.Helper()
	schema := registry.Map()[name]
	if schema == nil {
		t.Fatalf("the registry holds no component %s: %v", name, names(registry))
	}
	encoded, err := json.Marshal(schema)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	return decoded
}

func property(t *testing.T, registry huma.Registry, name, member string) map[string]any {
	t.Helper()
	properties, _ := component(t, registry, name)["properties"].(map[string]any)
	schema, _ := properties[member].(map[string]any)
	if schema == nil {
		t.Fatalf("%s holds no member %s: %v", name, member, properties)
	}
	return schema
}

func names(registry huma.Registry) []string {
	var held []string
	for name := range registry.Map() {
		held = append(held, name)
	}
	slices.Sort(held)
	return held
}

func requireJSON(t *testing.T, what string, got any, want string) {
	t.Helper()
	var wanted any
	if err := json.Unmarshal([]byte(want), &wanted); err != nil {
		t.Fatalf("%s: the wanted JSON does not parse: %v", what, err)
	}
	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var decoded any
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(decoded, wanted) {
		t.Errorf("%s is %s, want %s", what, encoded, want)
	}
}
