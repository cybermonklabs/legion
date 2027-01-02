package strictjson_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/strictjson"
)

func TestUniqueRefusesARepeatedNameAtAnyDepthAndTrailingText(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		raw    string
		unique bool
	}{
		{`{"a":1,"b":[{"c":1},{"c":2}]}`, true},
		{`[1,"a",null]`, true},
		{`{"a":1,"a":2}`, false},
		{`{"a":{"b":1,"b":2}}`, false},
		{`[{"a":1,"a":1}]`, false},
		{`{"a":1} {}`, false},
		{`{"a":1`, false},
		{``, false},
	} {
		if err := strictjson.Unique([]byte(row.raw)); (err == nil) != row.unique {
			t.Errorf("Unique(%s) = %v, want unique %v", row.raw, err, row.unique)
		}
	}
}

func TestFieldsRequiresExactlyTheNamedMembers(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		raw   string
		valid bool
	}{
		{`{"a":1,"b":null}`, true},
		{`{"a":1,"b":2}`, true},
		{`{"a":null,"b":2}`, false},
		{`{"a":1}`, false},
		{`{"a":1,"b":2,"c":3}`, false},
		{`{"a":1,"c":2}`, false},
		{`[]`, false},
		{`null`, false},
	} {
		if _, err := strictjson.Fields([]byte(row.raw), []string{"a", "b"}, "b"); (err == nil) != row.valid {
			t.Errorf("Fields(%s) = %v, want valid %v", row.raw, err, row.valid)
		}
	}
}

func TestDecodeRefusesWhatUniqueOrFieldsRefusesAndAWrongType(t *testing.T) {
	t.Parallel()
	type value struct {
		A int    `json:"a"`
		B string `json:"b"`
	}
	var decoded value
	if err := strictjson.Decode([]byte(`{"a":1,"b":"x"}`), &decoded, []string{"a", "b"}); err != nil || decoded != (value{A: 1, B: "x"}) {
		t.Fatalf("Decode = %+v, %v, want {A:1 B:x}", decoded, err)
	}
	for _, raw := range []string{`{"a":1,"b":"x","b":"y"}`, `{"a":1}`, `{"a":"1","b":"x"}`, `{"a":1,"b":"x"} 1`} {
		if err := strictjson.Decode([]byte(raw), &decoded, []string{"a", "b"}); err == nil {
			t.Errorf("Decode accepted %s", raw)
		}
	}
	var narrow struct {
		A int `json:"a"`
	}
	if err := strictjson.Decode([]byte(`{"a":1,"b":"x"}`), &narrow, []string{"a", "b"}); err == nil {
		t.Error("Decode accepted a member its destination has no field for")
	}
}
