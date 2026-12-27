package frameprojects

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/roleframe"
)

func TestTheEdgeAndTheRelayReadAFramesFieldsAlike(t *testing.T) {
	t.Parallel()
	const bom = "\xef\xbb\xbf"
	const plain = `{"topic":"notifications.agent.ses_v","role":"legion-priv-priv-1-tester"}`
	const topic, role = "notifications.agent.ses_v", "legion-priv-priv-1-tester"
	for _, tc := range []struct {
		name        string
		data        []byte
		topic, role string
		withheld    error
		relay       bool
	}{
		{"a frame's topic and role mark", []byte(plain), topic, role, nil, true},
		{"past one byte order mark", []byte(bom + plain), topic, role, nil, true},
		{"keys written with escapes", []byte(`{"top\u0069c":"` + topic + `","r\u006fle":"` + role + `"}`), topic, role, nil, true},
		{"beside a value nested 10,001 deep", []byte(strings.TrimSuffix(plain, "}") + `,"nested":` + strings.Repeat("[", 10_001) + `"]]}\"{"` + strings.Repeat("]", 10_001) + "}"),
			topic, role, nil, true},
		{"after brackets, a comma and an escaped quote in a string", []byte(`{"x":"]},\"{[","topic":"` + topic + `"}`), topic, "", nil, true},
		{"after a misspelt literal", []byte(`{"topic":"` + topic + `","x":tru,"role":"` + role + `"}`), topic, role, nil, true},
		{"with JSON whitespace around every token", []byte(" \n{ \"topic\" :\t\"" + topic + "\" ,\r\"role\": \"" + role + "\" }\n"), topic, role, nil, true},
		{"a topic that is no string beside a role mark", []byte(`{"topic":7,"role":"` + role + `"}`), "", role, nil, true},
		{"a null topic", []byte(`{"topic":null}`), "", "", nil, true},
		{"an empty object", []byte(`{}`), "", "", nil, true},
		{"text after the object, which the relay refuses and the edge reads", []byte(plain + " x"), topic, role, nil, false},
		{"two byte order marks", []byte(bom + bom + plain), "", "", nil, false},
		{"an array", []byte(`[` + plain + `]`), "", "", nil, false},
		{"an object with no end", []byte(`{"topic":"` + topic + `"`), "", "", nil, false},
		{"a key with a bad escape", []byte(`{"top\x":"` + topic + `"}`), "", "", nil, false},
		{"a repeated topic key", []byte(`{"topic":"` + topic + `","topic":"notifications.agent.ses_w"}`), "", "", ErrAmbiguousKey, true},
		{"a __proto__ key", []byte(`{"__proto__":{"topic":"` + topic + `"}}`), "", "", ErrPrototypeKey, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			frame, relayErr := roleframe.Read(tc.data)
			if (relayErr == nil) != tc.relay {
				t.Fatalf("roleframe.Read(%s) = %v; want a read %t", tc.data, relayErr, tc.relay)
			}
			for _, field := range []struct{ key, want string }{{"topic", tc.topic}, {"role", tc.role}} {
				wantErr := tc.withheld
				if field.key == "role" && !errors.Is(tc.withheld, ErrPrototypeKey) {
					wantErr = nil
				}
				value, named, err := Field(tc.data, field.key)
				if !errors.Is(err, wantErr) || (err != nil) != (wantErr != nil) {
					t.Fatalf("Field(%s, %q) answers %v, want %v", tc.data, field.key, err, wantErr)
				}
				if err != nil {
					continue
				}
				if value != field.want || named != (field.want != "") {
					t.Fatalf("the edge reads the %s of %s as %q (named %t), want %q", field.key, tc.data, value, named, field.want)
				}
				if relayErr != nil {
					continue
				}
				if got, _ := roleframe.FieldText(field.key, map[string]json.RawMessage{"topic": frame.Topic, "role": frame.Mark}[field.key]); got != field.want {
					t.Fatalf("the relay reads the %s of %s as %q, the edge %q", field.key, tc.data, got, field.want)
				}
			}
		})
	}
}
