package requiredmembers

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestUnionReferencesKeepRecursiveObjectsFinite(t *testing.T) {
	t.Parallel()
	operations, err := Read([]byte(`{"paths":{"/api/v2/items":{"post":{"requestBody":{"required":true,"content":{"application/json":{"schema":{"oneOf":[{"$ref":"#/components/schemas/Node"},{"type":"null"}]}}}}}}},"components":{"schemas":{"Node":{"type":"object","required":["name"],"properties":{"name":{"type":"string"},"next":{"oneOf":[{"$ref":"#/components/schemas/Node"},{"type":"null"}]}}}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	forms, err := operations[0].Forms(Sample{Body: json.RawMessage(`{"name":"seed","next":null}`)})
	if err != nil {
		t.Fatal(err)
	}
	seen := false
	for _, form := range forms {
		for _, mutation := range form.Mutations {
			seen = seen || mutation.Pointer == "/body/next/name"
		}
	}
	if !seen {
		t.Fatal("no request removes the recursive union arm's required name")
	}
}

func TestAllOfReferenceCycleReturnsAnError(t *testing.T) {
	t.Parallel()
	operations, err := Read([]byte(`{"paths":{"/api/v2/items":{"post":{"requestBody":{"required":true,"content":{"application/json":{"schema":{"$ref":"#/components/schemas/Loop"}}}}}}},"components":{"schemas":{"Loop":{"allOf":[{"$ref":"#/components/schemas/Loop"}]}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := operations[0].Forms(Sample{}); err == nil || !strings.Contains(err.Error(), "Loop") {
		t.Fatalf("allOf cycle: %v, want a named schema error", err)
	}
}
