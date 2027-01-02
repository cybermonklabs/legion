package goingapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestTheRowOfAWriteThatMakesItsRecordNamesNoNewID(t *testing.T) {
	t.Parallel()
	accept := Operation{
		Name: "PUT /api/v2/issues/{key}/steps/{id}", Method: http.MethodPut, Pattern: "/api/v2/issues/{key}/steps/{id}",
		Description: "Record a step run.", Row: "Record your acceptance of", New: "id",
		Body: json.RawMessage(`{"type":"object","properties":{"result":{"type":["null","string"],"enum":["passed","failed",null]}}}`),
	}
	catalogue, err := New([]Operation{accept}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	const made = "5b0e3c1d-2f4a-4b6c-8d9e-0a1b2c3d4e5f"
	call := Call{Method: http.MethodPut, Path: "/api/v2/issues/FERRY-1/steps/" + made, Body: map[string]any{"result": "passed"}}
	if said := Said(accept, catalogue.Values(accept, call, map[string]string{"key": "FERRY-1", "id": made}, nil)); strings.Contains(said, made) || !strings.Contains(said, "FERRY-1") {
		t.Fatalf("the row says %q; want the issue and not the new id %s, which names nothing the person knows", said, made)
	}
}
