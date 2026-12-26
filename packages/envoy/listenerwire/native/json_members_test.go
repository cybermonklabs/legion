package native_test

import (
	"testing"

	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestCheckJSONMembers(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		raw     string
		refused bool
	}{
		{"object", ` {"a":1,"b":{"a":2}} `, false},
		{"array", `[{"a":1},{"a":2}]`, false},
		{"scalar", `"text"`, false},
		{"escaped supplementary character", `{"a":"\ud83d\ude00"}`, false},
		{"duplicate", `{"a":1,"a":2}`, true},
		{"escaped duplicate", `{"a":1,"\u0061":2}`, true},
		{"nested duplicate", `{"b":{"a":1,"a":2}}`, true},
		{"array nested duplicate", `[{"a":1,"a":2}]`, true},
		{"empty duplicate name", `{"":1,"":2}`, true},
		{"malformed", `{`, true},
		{"empty", ``, true},
		{"trailing value", `{} {}`, true},
		{"invalid UTF-8", "{\"a\":\"\xff\"}", true},
		{"high surrogate", `{"a":"\ud800"}`, true},
		{"low surrogate", `{"a":"\udfff"}`, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if err := native.CheckJSONMembers([]byte(row.raw)); (err != nil) != row.refused {
				t.Fatalf("CheckJSONMembers(%q) = %v, refused %t", row.raw, err, row.refused)
			}
		})
	}
}

func TestCheckJSONTextKeepsTextOnlyValidation(t *testing.T) {
	t.Parallel()
	if err := native.CheckJSONText([]byte(`{`)); err != nil {
		t.Fatalf("text-only validation checked JSON syntax: %v", err)
	}
}
