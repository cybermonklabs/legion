package pmdoc

import (
	"encoding/json"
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
		name, source     string
		copyWithoutState bool
	}{
		{"different-content-rule", "callout", false},
		{"missing-state", "ask", true},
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
				if string(typ["name"]) != `"`+row.source+`"` {
					continue
				}
				if row.copyWithoutState {
					copy := make(map[string]json.RawMessage, len(typ))
					for name, value := range typ {
						copy[name] = value
					}
					typ = copy
					typ["name"] = json.RawMessage(`"inquiry"`)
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
					types = append(types, typ)
				}
				typ["waits_on_person"] = json.RawMessage(`true`)
				var err error
				if manifest["types"], err = json.Marshal(types); err != nil {
					t.Fatal(err)
				}
				raw, err := json.Marshal(manifest)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := compileManifest(raw); err == nil {
					t.Errorf("compileManifest accepted waiting type %s (%s); want refusal", typ["name"], row.name)
				}
				return
			}
			t.Fatalf("the embedded manifest has no %s type", row.source)
		})
	}
}
