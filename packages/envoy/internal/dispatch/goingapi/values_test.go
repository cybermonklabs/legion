package goingapi

import (
	"encoding/json"
	"net/http"
	"testing"
)

func TestARowShowsEachValueInWordsAndLetsThePersonEditWhatItsSchemaTypes(t *testing.T) {
	t.Parallel()
	state := Operation{
		Name: "PUT /api/v2/asks/{id}/state", Method: http.MethodPut, Pattern: "/api/v2/asks/{id}/state",
		Description: "Move an ask to a state, its body by state (answered or declined). An answer needs the person scope.",
		Picks:       map[string]any{"state": "answered"},
		Body: json.RawMessage(`{"type":"object","properties":{
			"state":{"type":"string","enum":["answered","declined"]},
			"selected":{"type":"array","items":{"type":"string"}},
			"text":{"type":["string","null"]},
			"priority":{"$ref":"#/components/schemas/Priority"},
			"parent":{"type":"string"},
			"actor":{"type":"object","properties":{"id":{"type":"string"}}}}}`),
	}
	catalogue, err := New([]Operation{state}, nil, map[string]json.RawMessage{
		"Priority": json.RawMessage(`{"type":"integer","enum":[0,1,2,3,4]}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	call := Call{Method: http.MethodPut, Path: "/api/v2/asks/a-1/state", Body: map[string]any{
		"state": "answered", "selected": []any{"Ship", "Hold"}, "text": nil, "priority": json.Number("2"),
		"parent": "$0", "actor": map[string]any{"id": "s-1"},
	}}
	values := catalogue.Values(state, call, map[string]string{"id": "a-1"})
	want := map[string]struct {
		in, kind string
		editable bool
	}{
		"id": {"path", "string", false}, "state": {"body", "string", false}, "selected": {"body", "array", true},
		"text": {"body", "string", true}, "priority": {"body", "integer", true}, "parent": {"body", "string", false},
		"actor": {"body", "", false},
	}
	if len(values) != len(want) {
		t.Fatalf("the row shows %d values, want %d: %+v", len(values), len(want), values)
	}
	for _, value := range values {
		expected, held := want[value.Name]
		if !held || value.In != expected.in || value.Type != expected.kind || value.Editable != expected.editable {
			t.Errorf("%s shows in %q, type %q, editable %t; want %+v", value.Name, value.In, value.Type, value.Editable, expected)
		}
		if value.Name == "priority" && len(value.Allowed) != 5 {
			t.Errorf("priority allows %v, want the five its schema lists", value.Allowed)
		}
	}
	said := Said(state, values)
	const words = "Move an ask to a state: id a-1; actor (id s-1); parent what change 1 makes; priority 2; selected Ship, Hold; state answered; text none"
	if said != words {
		t.Errorf("the row says %q, want %q", said, words)
	}
}
