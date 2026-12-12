package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math"
	"testing"
)

func TestCanonicalJSONSortedCompactASCII(t *testing.T) {
	value := map[string]any{
		"z": []any{true, nil, "é😀\u2028\x7f"},
		"a": map[string]any{"Ω": "<>&/", "b": "\"\\\b\f\n\r\t\x01"},
	}
	const want = `{"a":{"b":"\"\\\b\f\n\r\t\u0001","\u03a9":"<>&/"},"z":[true,null,"\u00e9\ud83d\ude00\u2028\u007f"]}`
	got, err := canonicalJSON(nil, value)
	if err != nil || string(got) != want {
		t.Fatalf("canonical JSON = %s, %v; want %s", got, err, want)
	}
	identity, err := encodeIdentity(value)
	if expected := fmt.Sprintf("v1:sha256:%x", sha256.Sum256([]byte(want))); err != nil || identity != expected {
		t.Fatalf("identity = %q, %v; want %q", identity, err, expected)
	}
}

func TestCanonicalJSONNumbersMatchPythonSpelling(t *testing.T) {
	for _, test := range []struct{ input, want string }{
		{"9007199254740993", "9007199254740993"}, {"-0", "0"},
		{"1.0", "1.0"}, {"-0.0", "-0.0"}, {"1e-4", "0.0001"},
		{"1e-5", "1e-05"}, {"1e15", "1000000000000000.0"},
		{"1e16", "1e+16"}, {"1.25e20", "1.25e+20"},
	} {
		t.Run(test.input, func(t *testing.T) {
			got, err := canonicalJSON(nil, json.Number(test.input))
			if err != nil || string(got) != test.want {
				t.Fatalf("canonical number = %s, %v; want %s", got, err, test.want)
			}
		})
	}
}

func TestCanonicalJSONRefusesLossyOrInvalidValues(t *testing.T) {
	for _, value := range []any{
		"\xff", math.Inf(1), math.NaN(), json.Number("true"),
		json.Number("1 "), json.Number("01"), json.Number("1e999"), make(chan int),
	} {
		if _, err := encodeIdentity(value); err == nil {
			t.Fatalf("accepted invalid value %#v", value)
		}
	}
}
