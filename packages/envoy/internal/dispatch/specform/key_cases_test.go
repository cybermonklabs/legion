package specform

import (
	"encoding/json"
	"os"
	"slices"
	"testing"
)

// TestTheLinkRuleReadsTheKeyCases reads the shared key cases
// (packages/envoy/dispatchwire/testdata/cases/keys.json) through the link rule: with every project
// held, the keys referenceForms reads as a Dispatch record named by its key in a line that is an
// input alone are exactly the input's spec_word column, the keys that stand as a whole word of
// wordClass.
func TestTheLinkRuleReadsTheKeyCases(t *testing.T) {
	raw, err := os.ReadFile("../../../dispatchwire/testdata/cases/keys.json")
	if err != nil {
		t.Fatalf("read the key cases: %v", err)
	}
	var cases []struct {
		Input    string   `json:"input"`
		SpecWord []string `json:"spec_word"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil || len(cases) == 0 {
		t.Fatalf("read %d key cases: %v", len(cases), err)
	}
	held := Context{IsProjectKey: func(string) bool { return true }}
	for _, c := range cases {
		keys := []string{}
		for _, form := range referenceForms(held, nil, c.Input, false) {
			if form.rule == ruleDispatchLink && form.named.form == byKey {
				keys = append(keys, c.Input[form.start:form.end])
			}
		}
		if !slices.Equal(keys, c.SpecWord) {
			t.Errorf("the link rule reads the keys %q in %q, want spec_word %q", keys, c.Input, c.SpecWord)
		}
	}
}
