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
		raw, err := json.Marshal(asOfVersion(embedded.schema, 11))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := compileManifest(raw); err != nil {
			t.Fatalf("compile the embedded manifest projected to version 11: %v", err)
		}
	})
	for _, row := range []struct {
		name          string
		differentRule bool
		wantError     string
	}{
		{"different-content-rule", true, "must have content"},
		{"missing-state", false, `must declare attribute "state"`},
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
				if row.differentRule {
					typ["content"] = json.RawMessage(`"block+"`)
				} else {
					var attrs map[string]json.RawMessage
					if err := json.Unmarshal(typ["attributes"], &attrs); err != nil {
						t.Fatal(err)
					}
					if _, ok := attrs["state"]; !ok {
						t.Fatal("the embedded ask has no state attribute to remove")
					}
					delete(attrs, "state")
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
				if _, err := compileManifest(raw); err == nil || !strings.Contains(err.Error(), `waiting type "inquiry" `+row.wantError) {
					t.Errorf("compileManifest (%s) = %v; want waiting type refusal: %s", row.name, err, row.wantError)
				}
				return
			}
			t.Fatal("the embedded manifest has no ask type")
		})
	}
}
