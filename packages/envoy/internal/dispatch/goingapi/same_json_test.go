package goingapi

import (
	"encoding/json"
	"testing"
)

func TestAFixedOrListedValueMatchesOnlyAValueOfItsOwnType(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		held, sent any
		same       bool
	}{
		{"null and the words of null", nil, "<nil>", false},
		{"a number and its words", 1.0, "1", false},
		{"true and its words", true, "true", false},
		{"null and null", nil, nil, true},
		{"a number read as words and as a float", json.Number("1"), 1.0, true},
		{"one object in two orders", map[string]any{"a": 1.0, "b": "x"}, map[string]any{"b": "x", "a": json.Number("1")}, true},
	} {
		if got := sameJSON(tc.held, tc.sent); got != tc.same {
			t.Errorf("%s: sameJSON(%#v, %#v) = %t, want %t", tc.name, tc.held, tc.sent, got, tc.same)
		}
	}
}
