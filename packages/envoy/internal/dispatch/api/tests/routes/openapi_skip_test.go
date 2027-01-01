//go:build testhooks

package routes_test

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func TestLegionAdmissionPublicSchemaMatchesItsMarshaler(t *testing.T) {
	t.Parallel()
	cap, p0 := 3, 0
	admission := legion.Admission{
		Cap: &cap, P0Holders: &p0,
		Active: []string{"A-1"}, Waiting: []string{"A-2"}, Trees: []string{"A-1"},
		Blocked: []legion.BlockedIssue{{Issue: "A-2", BlockedBy: []string{"A-3"}}},
		Rank:    &legion.AdmissionRank{},
		Held:    []legion.HeldIssue{{Issue: "A-4", Reason: legion.HoldDesignGate}},
	}
	wantHeld := []legion.HeldIssue{{Issue: "A-4", Reason: legion.HoldDesignGate}}
	emitter, _ := api.NewOpenAPIEmitterForTest(core.ApiV2ForTest, nil)
	root, err := api.OpenAPIEmitterSchemaForTest(emitter, legion.Admission{})
	if err != nil {
		t.Fatal(err)
	}
	components := api.OpenAPIEmitterReflectorForTest(emitter).SpecEns().ComponentsEns().Schemas
	name, ok := root["$ref"].(string)
	if !ok {
		t.Fatalf("admission schema has no reference: %v", root)
	}
	name = strings.TrimPrefix(name, routing.SchemaPrefix)
	declared := components[name]
	properties, ok := declared["properties"].(map[string]any)
	if !ok {
		t.Fatalf("admission schema has no properties: %v", declared)
	}
	if _, hidden := properties["held"]; hidden {
		t.Errorf("public admission schema exposes held: %v", properties["held"])
	}
	if _, hidden := components["HeldIssue"]; hidden {
		t.Error("reflecting public admission declares its hidden HeldIssue type")
	}

	const location = "https://example.test/admission.schema.json"
	compiler := jsonschema.NewCompiler()
	compiler.DefaultDraft(jsonschema.Draft2020)
	document, err := json.Marshal(map[string]any{
		"$ref":       root["$ref"],
		"components": map[string]any{"schemas": components},
	})
	if err != nil {
		t.Fatal(err)
	}
	resource, err := jsonschema.UnmarshalJSON(bytes.NewReader(document))
	if err != nil {
		t.Fatal(err)
	}
	if err := compiler.AddResource(location, resource); err != nil {
		t.Fatal(err)
	}
	schema, err := compiler.Compile(location)
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []any{admission, &admission} {
		body, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		decoded, err := jsonschema.UnmarshalJSON(bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		public, ok := decoded.(map[string]any)
		if !ok {
			t.Fatalf("public admission is no object: %s", body)
		}
		if _, hidden := public["held"]; hidden {
			t.Errorf("public admission exposes held: %s", body)
		}
		if !reflect.DeepEqual(admission.Held, wantHeld) {
			t.Errorf("public marshal mutates its source: held = %v, want %v", admission.Held, wantHeld)
		}
		if err := schema.Validate(public); err != nil {
			t.Fatalf("public admission does not match its schema: %v\n%s", err, body)
		}
		for _, field := range []string{"held", "unexpected"} {
			public[field] = true
			err := schema.Validate(public)
			delete(public, field)
			if err == nil || !strings.Contains(err.Error(), field) {
				t.Errorf("public schema accepts undeclared %s, or does not name it: %v", field, err)
			}
		}
	}
	if failures := api.OpenAPIEmitterFailuresForTest(emitter); len(failures) != 0 {
		t.Errorf("reflecting admission failed: %v", failures)
	}
}

type openAPIExtraMemberMarshaler struct {
	Shown string `json:"shown"`
}

func (value openAPIExtraMemberMarshaler) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Shown string `json:"shown"`
		Extra bool   `json:"extra"`
	}{Shown: value.Shown, Extra: true})
}

func TestAnUnmodeledCustomMarshalerIsNotClosedByAdmissionSchemaPolicy(t *testing.T) {
	t.Parallel()
	emitter, _ := api.NewOpenAPIEmitterForTest(core.ApiV2ForTest, nil)
	root, err := api.OpenAPIEmitterSchemaForTest(emitter, openAPIExtraMemberMarshaler{})
	if err != nil {
		t.Fatal(err)
	}
	const location = "https://example.test/custom-marshaler.schema.json"
	compiler := jsonschema.NewCompiler()
	compiler.DefaultDraft(jsonschema.Draft2020)
	document, err := json.Marshal(map[string]any{
		"$ref":       root["$ref"],
		"components": map[string]any{"schemas": api.OpenAPIEmitterReflectorForTest(emitter).SpecEns().ComponentsEns().Schemas},
	})
	if err != nil {
		t.Fatal(err)
	}
	resource, err := jsonschema.UnmarshalJSON(bytes.NewReader(document))
	if err != nil {
		t.Fatal(err)
	}
	if err := compiler.AddResource(location, resource); err != nil {
		t.Fatal(err)
	}
	schema, err := compiler.Compile(location)
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(openAPIExtraMemberMarshaler{Shown: "present"})
	if err != nil {
		t.Fatal(err)
	}
	value, err := jsonschema.UnmarshalJSON(bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if err := schema.Validate(value); err != nil {
		t.Fatalf("the admission policy closes another marshaler's emitted members: %v", err)
	}
}
