package delivery

import (
	"encoding/json"
	"os"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/attributiontext"
)

func TestAttributionReadsTheKeyCases(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../text/testdata/cases/keys.json")
	if err != nil {
		t.Fatalf("read the key cases: %v", err)
	}
	var cases []struct {
		Input  string   `json:"input"`
		AsWord []string `json:"as_word"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil || len(cases) == 0 {
		t.Fatalf("read %d key cases: %v", len(cases), err)
	}
	for _, c := range cases {
		if got := attributiontext.Keys(c.Input); !slices.Equal(got, c.AsWord) {
			t.Errorf("attributiontext.Keys(%q) = %q, want as_word %q", c.Input, got, c.AsWord)
		}
		trailer := "Fix the widget.\n\nDispatch: " + c.Input
		if got := attributiontext.TrailerKeys(trailer); !slices.Equal(got, c.AsWord) {
			t.Errorf("attributiontext.TrailerKeys(%q) = %q, want as_word %q", trailer, got, c.AsWord)
		}
		if got := mentionsIssue(c.Input, c.Input); got != slices.Contains(c.AsWord, c.Input) {
			t.Errorf("mentionsIssue(%q, %q) = %t, want it exactly where as_word %q holds the input", c.Input, c.Input, got, c.AsWord)
		}
	}
}
