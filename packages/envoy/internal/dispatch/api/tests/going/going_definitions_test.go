//go:build testhooks

package going_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
)

func schemaRefs(raw json.RawMessage) []string {
	var value any
	if len(raw) == 0 || json.Unmarshal(raw, &value) != nil {
		return nil
	}
	var refs []string
	var walk func(any)
	walk = func(value any) {
		switch typed := value.(type) {
		case map[string]any:
			if ref, named := typed["$ref"].(string); named {
				refs = append(refs, ref)
			}
			for _, inner := range typed {
				walk(inner)
			}
		case []any:
			for _, inner := range typed {
				walk(inner)
			}
		}
	}
	walk(value)
	return refs
}

func TestEverySchemaAnOperationOfTheCatalogueNamesIsADefinitionOfIt(t *testing.T) {
	t.Parallel()
	catalogue, err := api.BuildGoingAPIForTest(servedV2Routes())
	if err != nil {
		t.Fatalf("%s: %v", goingCatalogueFor, err)
	}
	definitions := catalogue.Definitions()
	walked, arms := 0, 0
	for _, operation := range catalogue.Operations() {
		schemas := map[string]json.RawMessage{"body": operation.Body, "answer": operation.Answer}
		for _, parameter := range operation.Query {
			schemas["query "+parameter.Name] = parameter.Schema
		}
		if len(operation.Picks) != 0 {
			arms++
		}
		for part, raw := range schemas {
			pending := schemaRefs(raw)
			seen := map[string]bool{}
			for len(pending) != 0 {
				ref := pending[0]
				pending = pending[1:]
				if seen[ref] {
					continue
				}
				seen[ref] = true
				walked++
				name, local := strings.CutPrefix(ref, "#/components/schemas/")
				held, declared := definitions[name]
				if !local || !declared {
					t.Errorf("%s: its %s names the schema %s, which the catalogue's definitions do not hold", operation.Name, part, ref)
					continue
				}
				pending = append(pending, schemaRefs(held)...)
			}
		}
	}
	if walked == 0 || arms == 0 {
		t.Fatalf("the walk read %d schema references and %d arms: it could not see an arm's body", walked, arms)
	}
	for _, name := range []string{"answered", "declined", "resolved", "retracted"} {
		operation, held := catalogue.Named(goingAskState + " state=" + name)
		if !held {
			continue
		}
		var body map[string]any
		if err := json.Unmarshal(operation.Body, &body); err != nil {
			t.Fatalf("%s: %v", operation.Name, err)
		}
		properties, _ := catalogue.Schema(body)["properties"].(map[string]any)
		if len(properties) == 0 {
			t.Errorf("%s takes the body %s, which declares no member of its arm", operation.Name, operation.Body)
		}
	}
}
