package model

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/blockwire"
)

// A minutes attribute's value travels as the JSON number of the count its producer read (Minutes,
// which pmdoc gives as plain digits), whatever spelling its opening line holds (Value), and every
// other value as a JSON string, a string that spells a number among them; a Go reader reads either
// back as text. MarshalJSON reads no spelling itself: a value whose producer gave no count travels
// as Value's string, whatever its kind. A reader holds an absent value or a null as "" and refuses
// a value that is neither a string nor a number.
func TestBlockAttributeValueWire(t *testing.T) {
	for _, tc := range []struct {
		value blockwire.BlockAttributeValue
		wire  string
		read  string
	}{
		{blockwire.BlockAttributeValue{Name: "size", Value: "90", Kind: "minutes", Minutes: "90"}, `{"name":"size","value":90,"kind":"minutes"}`, "90"},
		{blockwire.BlockAttributeValue{Name: "size", Value: "090", Kind: "minutes", Minutes: "90"}, `{"name":"size","value":90,"kind":"minutes"}`, "90"},
		{blockwire.BlockAttributeValue{Name: "size", Value: "90m", Kind: "minutes", Minutes: "90"}, `{"name":"size","value":90,"kind":"minutes"}`, "90"},
		{blockwire.BlockAttributeValue{Name: "size", Value: "0m", Kind: "minutes", Minutes: "0"}, `{"name":"size","value":0,"kind":"minutes"}`, "0"},
		{blockwire.BlockAttributeValue{Name: "size", Value: "12000", Kind: "minutes", Minutes: "12000"}, `{"name":"size","value":12000,"kind":"minutes"}`, "12000"},
		{blockwire.BlockAttributeValue{Name: "size", Value: "90", Kind: "minutes"}, `{"name":"size","value":"90","kind":"minutes"}`, "90"},
		{blockwire.BlockAttributeValue{Name: "title", Value: "90m", Kind: "string"}, `{"name":"title","value":"90m","kind":"string"}`, "90m"},
		{blockwire.BlockAttributeValue{Name: "title", Value: "90", Kind: "string"}, `{"name":"title","value":"90","kind":"string"}`, "90"},
		{blockwire.BlockAttributeValue{Name: "serves", Value: "dispatch://CORE-1/spec#b-r1", Kind: "block[]"}, `{"name":"serves","value":"dispatch://CORE-1/spec#b-r1","kind":"block[]"}`, "dispatch://CORE-1/spec#b-r1"},
	} {
		encoded, err := json.Marshal(tc.value)
		if err != nil {
			t.Errorf("encode %+v: %v", tc.value, err)
			continue
		}
		if string(encoded) != tc.wire {
			t.Errorf("encode %+v = %s, want %s", tc.value, encoded, tc.wire)
		}
		var read blockwire.BlockAttributeValue
		if err := json.Unmarshal(encoded, &read); err != nil {
			t.Errorf("decode %s: %v", encoded, err)
			continue
		}
		if want := (blockwire.BlockAttributeValue{Name: tc.value.Name, Value: tc.read, Kind: tc.value.Kind}); read != want {
			t.Errorf("decode %s = %+v, want %+v", encoded, read, want)
		}
	}
	for _, wire := range []string{`{"name":"size","kind":"minutes"}`, `{"name":"size","value":null,"kind":"minutes"}`} {
		var read blockwire.BlockAttributeValue
		if err := json.Unmarshal([]byte(wire), &read); err != nil || read != (blockwire.BlockAttributeValue{Name: "size", Kind: "minutes"}) {
			t.Errorf("decode %s = %+v, %v; want the value held as \"\"", wire, read, err)
		}
	}
	for _, wire := range []string{`{"name":"size","value":true,"kind":"minutes"}`, `{"name":"size","value":[90],"kind":"minutes"}`} {
		var read blockwire.BlockAttributeValue
		if err := json.Unmarshal([]byte(wire), &read); err == nil {
			t.Errorf("decode %s = %+v, want a refusal", wire, read)
		}
	}
}
