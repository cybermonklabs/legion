package rolegeneration_test

import (
	"bytes"
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/rolegeneration"
)

var validPairs = []string{
	"generation", "3",
	"recovery_id", `"A"`,
	"state", `"moving"`,
	"from", "null",
	"stamp", "null",
}

func bodyOf(pairs ...string) string {
	var b strings.Builder
	b.WriteByte('{')
	for i := 0; i < len(pairs); i += 2 {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.Quote(pairs[i]) + ":" + pairs[i+1])
	}
	b.WriteByte('}')
	return b.String()
}

func with(key, value string) string {
	pairs := append([]string(nil), validPairs...)
	for i := 0; i < len(pairs); i += 2 {
		if pairs[i] == key {
			pairs[i+1] = value
		}
	}
	return bodyOf(pairs...)
}

func without(key string) string {
	var pairs []string
	for i := 0; i < len(validPairs); i += 2 {
		if validPairs[i] != key {
			pairs = append(pairs, validPairs[i], validPairs[i+1])
		}
	}
	return bodyOf(pairs...)
}

func TestGenerationObjectRejectsUnreadableBody(t *testing.T) {
	t.Parallel()
	valid := bodyOf(validPairs...)
	if _, err := rolegeneration.Decode([]byte(valid)); err != nil {
		t.Fatalf("the readable body %s does not decode: %v", valid, err)
	}
	cases := []struct{ name, raw string }{
		{"truncated JSON", valid[:len(valid)/2]},
		{"not an object", `[3,"A","moving",null,null]`},
		{"unknown field", bodyOf(append(append([]string(nil), validPairs...), "holder", `"x"`)...)},
		{"missing generation", without("generation")},
		{"missing recovery_id", without("recovery_id")},
		{"missing state", without("state")},
		{"missing from", without("from")},
		{"missing stamp", without("stamp")},
		{"duplicate key", bodyOf(append([]string{"generation", "4"}, validPairs...)...)},
		{"generation as a string", with("generation", `"3"`)},
		{"generation 1.5", with("generation", "1.5")},
		{"generation 1e3", with("generation", "1e3")},
		{"generation -1", with("generation", "-1")},
		{"generation 0", with("generation", "0")},
		{"recovery_id empty", with("recovery_id", `""`)},
		{"recovery_id not a string", with("recovery_id", "7")},
		{"state neither moving nor serving", with("state", `"paused"`)},
		{"from as a string", with("from", `"6"`)},
		{"from negative", with("from", "-1")},
		{"stamp as a number", with("stamp", "5")},
		{"trailing data after the object", valid + ` x`},
		{"a second object after the object", valid + `{}`},
		{"over the read limit", with("recovery_id", `"`+strings.Repeat("x", rolegeneration.MaxBodyBytes)+`"`)},
	}
	for _, tc := range cases {
		if _, err := rolegeneration.Decode([]byte(tc.raw)); !errors.Is(err, rolegeneration.ErrUnreadable) {
			t.Errorf("Decode of a body with %s = %v, want ErrUnreadable", tc.name, err)
		}
	}
}

func TestGenerationBounds(t *testing.T) {
	t.Parallel()
	const maxGeneration int64 = 9007199254740991
	maxText := strconv.FormatInt(maxGeneration, 10)
	for _, generation := range []string{"1", maxText} {
		b, err := rolegeneration.Decode([]byte(with("generation", generation)))
		if err != nil || strconv.FormatInt(b.Generation, 10) != generation {
			t.Errorf("Decode of generation %s = %d, %v; want it read", generation, b.Generation, err)
		}
	}
	for _, generation := range []string{"0", "9007199254740992"} {
		if _, err := rolegeneration.Decode([]byte(with("generation", generation))); !errors.Is(err, rolegeneration.ErrUnreadable) {
			t.Errorf("Decode of generation %s = %v, want ErrUnreadable", generation, err)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestEncodeWritesWhatDecodeReads(t *testing.T) {
	t.Parallel()
	from, stamp := int64(0), "serving:2:t:n"
	for _, tc := range []struct {
		body rolegeneration.Body
		want string
	}{
		{moving(1, "A"), `{"generation":1,"recovery_id":"A","state":"moving","from":null,"stamp":null}`},
		{rolegeneration.Body{Generation: 2, RecoveryID: "r", State: rolegeneration.Serving, From: &from, Stamp: &stamp}, `{"generation":2,"recovery_id":"r","state":"serving","from":0,"stamp":"serving:2:t:n"}`},
	} {
		raw, err := tc.body.Encode()
		if err != nil || string(raw) != tc.want {
			t.Errorf("Encode(%+v) = %s, %v; want %s", tc.body, raw, err, tc.want)
			continue
		}
		back, err := rolegeneration.Decode(raw)
		if err != nil {
			t.Errorf("Decode(%s): %v", raw, err)
			continue
		}
		again, err := back.Encode()
		if err != nil || !bytes.Equal(again, raw) {
			t.Errorf("Decode(%s) encodes again as %s, %v", raw, again, err)
		}
	}

	negative, pastMax, notUTF8 := int64(-1), rolegeneration.MaxGeneration+1, "\xff"
	for name, b := range map[string]rolegeneration.Body{
		"generation 0":                         moving(0, "A"),
		"generation past max":                  moving(rolegeneration.MaxGeneration+1, "A"),
		"empty recovery id":                    moving(1, ""),
		"another state":                        {Generation: 1, RecoveryID: "A", State: "paused"},
		"negative from":                        {Generation: 1, RecoveryID: "A", State: rolegeneration.Moving, From: &negative},
		"from past max":                        {Generation: 1, RecoveryID: "A", State: rolegeneration.Moving, From: &pastMax},
		"recovery id not UTF-8":                moving(1, "\xff"),
		"stamp not UTF-8":                      {Generation: 1, RecoveryID: "A", State: rolegeneration.Moving, Stamp: &notUTF8},
		"over the read limit":                  moving(1, strings.Repeat("x", rolegeneration.MaxBodyBytes)),
		"JSON escaping exceeds the read limit": moving(1, strings.Repeat("<", rolegeneration.MaxBodyBytes/6)),
	} {
		if raw, err := b.Encode(); !errors.Is(err, rolegeneration.ErrWriteRefused) || errors.Is(err, rolegeneration.ErrUnreadable) {
			t.Errorf("Encode of a body with %s = %s, %v; want ErrWriteRefused and not ErrUnreadable", name, raw, err)
		}
	}
}
