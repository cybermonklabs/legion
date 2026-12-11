package model

import (
	"encoding/json"
	"testing"
)

// A minutes attribute's value travels as the JSON number of minutes its text spells, and every
// other kind's value as a JSON string, a string that spells a number among them; a Go reader reads
// either back as text. A stored version's opening line may write the minutes with leading zeros,
// which no JSON number holds, so the number is written from the integer the text spells rather
// than copied from the text. A minutes text that spells no whole number is refused, never written
// as a string a reader would take for the estimate. A reader holds an absent value or a null as ""
// and refuses a value that is neither a string nor a number.
func TestBlockAttributeValueWire(t *testing.T) {
	for _, tc := range []struct {
		value BlockAttributeValue
		wire  string
		read  string
	}{
		{BlockAttributeValue{Name: "size", Value: "90", Kind: "minutes"}, `{"name":"size","value":90,"kind":"minutes"}`, "90"},
		{BlockAttributeValue{Name: "size", Value: "090", Kind: "minutes"}, `{"name":"size","value":90,"kind":"minutes"}`, "90"},
		{BlockAttributeValue{Name: "size", Value: "1", Kind: "minutes"}, `{"name":"size","value":1,"kind":"minutes"}`, "1"},
		{BlockAttributeValue{Name: "size", Value: "10000", Kind: "minutes"}, `{"name":"size","value":10000,"kind":"minutes"}`, "10000"},
		{BlockAttributeValue{Name: "title", Value: "90", Kind: "string"}, `{"name":"title","value":"90","kind":"string"}`, "90"},
		{BlockAttributeValue{Name: "serves", Value: "dispatch://CORE-1/spec#b-r1", Kind: "block[]"}, `{"name":"serves","value":"dispatch://CORE-1/spec#b-r1","kind":"block[]"}`, "dispatch://CORE-1/spec#b-r1"},
	} {
		encoded, err := json.Marshal(tc.value)
		if err != nil {
			t.Errorf("encode %+v: %v", tc.value, err)
			continue
		}
		if string(encoded) != tc.wire {
			t.Errorf("encode %+v = %s, want %s", tc.value, encoded, tc.wire)
		}
		var read BlockAttributeValue
		if err := json.Unmarshal(encoded, &read); err != nil {
			t.Errorf("decode %s: %v", encoded, err)
			continue
		}
		if want := (BlockAttributeValue{Name: tc.value.Name, Value: tc.read, Kind: tc.value.Kind}); read != want {
			t.Errorf("decode %s = %+v, want %+v", encoded, read, want)
		}
	}
	for _, text := range []string{"90m", "1h30m", "", " 90", "-1", "+5", "1.5"} {
		if encoded, err := json.Marshal(BlockAttributeValue{Name: "size", Value: text, Kind: "minutes"}); err == nil {
			t.Errorf("encode minutes text %q = %s, want a refusal", text, encoded)
		}
	}
	for _, wire := range []string{`{"name":"size","kind":"minutes"}`, `{"name":"size","value":null,"kind":"minutes"}`} {
		var read BlockAttributeValue
		if err := json.Unmarshal([]byte(wire), &read); err != nil || read != (BlockAttributeValue{Name: "size", Kind: "minutes"}) {
			t.Errorf("decode %s = %+v, %v; want the value held as \"\"", wire, read, err)
		}
	}
	for _, wire := range []string{`{"name":"size","value":true,"kind":"minutes"}`, `{"name":"size","value":[90],"kind":"minutes"}`} {
		var read BlockAttributeValue
		if err := json.Unmarshal([]byte(wire), &read); err == nil {
			t.Errorf("decode %s = %+v, want a refusal", wire, read)
		}
	}
}
