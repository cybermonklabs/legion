package delivery

import (
	"encoding/json"
	"os"
	"slices"
	"testing"
)

// TestAttributionReadsTheKeyCases reads the shared key cases
// (packages/envoy/dispatchwire/testdata/cases/keys.json) through the attribution's two readings of
// a text: the keys a title, a body or a commit names (uniqueKeys) and those a `Dispatch:` trailer
// line names (trailerKeys) are, for a text that is an input, or a trailer of it, exactly the input's
// as_word column.
func TestAttributionReadsTheKeyCases(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../../dispatchwire/testdata/cases/keys.json")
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
		if got := uniqueKeys(c.Input); !slices.Equal(got, c.AsWord) {
			t.Errorf("uniqueKeys(%q) = %q, want as_word %q", c.Input, got, c.AsWord)
		}
		trailer := "Fix the widget.\n\nDispatch: " + c.Input
		if got := trailerKeys(trailer); !slices.Equal(got, c.AsWord) {
			t.Errorf("trailerKeys(%q) = %q, want as_word %q", trailer, got, c.AsWord)
		}
	}
}
