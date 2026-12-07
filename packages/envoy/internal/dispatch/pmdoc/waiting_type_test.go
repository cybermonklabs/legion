package pmdoc

import (
	"encoding/json"
	"maps"
	"strings"
	"testing"
)

func TestAWaitingTypeMustBeShapedAsAnAsk(t *testing.T) {
	t.Parallel()
	t.Run("embedded", func(t *testing.T) {
		if _, err := compileManifest(blockSchemaJSON); err != nil {
			t.Fatalf("compile the embedded manifest: %v", err)
		}
	})
	t.Run("version-11", func(t *testing.T) {
		// Nodes and marks are this build's own, projected beside the types as Install does.
		projected := asOfVersion(embedded.schema, 11)
		projected.Nodes, projected.Marks = embeddedElements(11)
		raw, err := json.Marshal(projected)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := compileManifest(raw); err != nil {
			t.Fatalf("compile the embedded manifest projected to version 11: %v", err)
		}
	})
	for _, row := range []struct {
		name        string
		attribute   string
		property    string
		replacement json.RawMessage
		wantError   string
	}{
		{name: "same-shape"},
		{name: "explicit-markdown-default", attribute: "state", property: "markdown", replacement: json.RawMessage(`true`)},
		{name: "different-content-rule", replacement: json.RawMessage(`"block+"`), wantError: "must have content"},
		{name: "missing-state", attribute: "state", wantError: `must declare attribute "state"`},
		{name: "state-without-server", attribute: "state", property: "server", wantError: `attribute "state" must have server`},
		{name: "answer-without-server", attribute: "answer", property: "server", wantError: `attribute "answer" must have server`},
		{name: "invalid-in-markdown", attribute: "invalid", property: "markdown", replacement: json.RawMessage(`true`), wantError: `attribute "invalid" must have markdown`},
		{name: "different-enum-choices", attribute: "state", property: "choices", replacement: json.RawMessage(`["open","answered","archived"]`), wantError: `attribute "state" must have choices`},
	} {
		t.Run(row.name, func(t *testing.T) {
			// Keep the new field in raw JSON so the test does not need the generated Go field.
			var manifest map[string]json.RawMessage
			if err := json.Unmarshal(blockSchemaJSON, &manifest); err != nil {
				t.Fatal(err)
			}
			var types []map[string]json.RawMessage
			if err := json.Unmarshal(manifest["types"], &types); err != nil {
				t.Fatal(err)
			}
			for _, typ := range types {
				if string(typ["name"]) != `"ask"` {
					continue
				}
				typ = maps.Clone(typ)
				typ["name"] = json.RawMessage(`"inquiry"`)
				switch {
				case row.attribute == "" && row.replacement != nil:
					typ["content"] = row.replacement
				case row.attribute != "":
					var attrs map[string]map[string]json.RawMessage
					if err := json.Unmarshal(typ["attributes"], &attrs); err != nil {
						t.Fatal(err)
					}
					properties, ok := attrs[row.attribute]
					if !ok {
						t.Fatalf("the embedded ask has no %q attribute to change", row.attribute)
					}
					if row.property == "" {
						delete(attrs, row.attribute)
					} else if row.replacement == nil {
						delete(properties, row.property)
					} else {
						properties[row.property] = row.replacement
					}
					var err error
					if typ["attributes"], err = json.Marshal(attrs); err != nil {
						t.Fatal(err)
					}
				}
				typ["waits_on_person"] = json.RawMessage(`true`)
				types = append(types, typ)
				var err error
				if manifest["types"], err = json.Marshal(types); err != nil {
					t.Fatal(err)
				}
				raw, err := json.Marshal(manifest)
				if err != nil {
					t.Fatal(err)
				}
				_, err = compileManifest(raw)
				if row.wantError == "" {
					if err != nil {
						t.Errorf("compileManifest (%s) = %v; want success", row.name, err)
					}
				} else if err == nil || !strings.Contains(err.Error(), `waiting type "inquiry" `+row.wantError) {
					t.Errorf("compileManifest (%s) = %v; want waiting type refusal: %s", row.name, err, row.wantError)
				}
				return
			}
			t.Fatal("the embedded manifest has no ask type")
		})
	}
}
