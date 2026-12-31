package goingplan

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestNestedArgumentEncodingKeepsLegacyBytes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ input, want string }{
		{`{"z":{"x":1,"x":2,"a":[],"o":{}},"s":"<>&\u2028\u2029\b\f\n\r\t\ud800","n":[1E+03,-0,1.00,1e999]}`, `{"n":[1E+03,-0,1.00,1e999],"s":"\u003c\u003e\u0026\u2028\u2029\b\f\n\r\t�","z":{"a":[],"o":{},"x":2}}`},
		{`{"same":{"x":1},"same":{"y":2},"nested":{"same":{"x":1},"same":{"y":2}}}`, `{"nested":{"same":{"y":2}},"same":{"y":2}}`},
		{`{"names":{"𐀀":1,"` + "\ue000" + `":2,"<":3},"utf8":"` + string([]byte{0xff}) + `"}`, `{"names":{"\u003c":3,"` + "\ue000" + `":2,"𐀀":1},"utf8":"�"}`},
	} {
		args, err := decodeArguments(json.RawMessage(tc.input))
		if err != nil {
			t.Fatal(err)
		}
		got, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != tc.want {
			t.Errorf("arguments = %s; want %s", got, tc.want)
		}
	}
}

func TestArgumentDecoderKeepsSyntaxAndDepthRefusals(t *testing.T) {
	t.Parallel()
	for _, input := range []string{`null`, `[]`, `{`, `{"a":[1,]}`, `{"a":}`, `{} true`, `{"a":` + strings.Repeat("[", 11000) + "0" + strings.Repeat("]", 11000) + "}"} {
		if _, err := decodeArguments(json.RawMessage(input)); err == nil || err.Error() != "arguments must be one JSON object" {
			t.Errorf("input length %d: %v", len(input), err)
		}
	}
	input := `{"a":` + strings.Repeat("[", 9000) + "0" + strings.Repeat("]", 9000) + "}"
	args, err := decodeArguments(json.RawMessage(input))
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.Marshal(args)
	if err != nil || string(got) != input {
		t.Fatalf("deep argument changed: length %d, %v", len(got), err)
	}
}
