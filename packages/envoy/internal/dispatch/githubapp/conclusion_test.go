package githubapp

import (
	"encoding/json"
	"os"
	"slices"
	"testing"
)

// documentedConclusions is the class each conclusion GitHub documents has, as dispatch://INFRA-7389
// decides it. The empty string is a check that has no conclusion yet.
var documentedConclusions = map[string]ConclusionClass{
	"success":         ClassPass,
	"failure":         ClassFail,
	"timed_out":       ClassFail,
	"startup_failure": ClassFail,
	"action_required": ClassFail,
	"stale":           ClassFail,
	"neutral":         ClassNoResult,
	"skipped":         ClassNoResult,
	"cancelled":       ClassCancelled,
	"pending":         ClassNotCompleted,
	"waiting":         ClassNotCompleted,
	"":                ClassNotCompleted,
}

// TestEveryConclusionGitHubDocumentsHasOneClass reads every conclusion enum of GitHub's OpenAPI
// description (testdata/github-conclusions.json, captured with the command of
// dispatch://INFRA-7389/spec, "Fixtures") and holds each value, and no conclusion, to its class. A
// value GitHub adds fails the test until it has a class.
func TestEveryConclusionGitHubDocumentsHasOneClass(t *testing.T) {
	raw, err := os.ReadFile("testdata/github-conclusions.json")
	if err != nil {
		t.Fatal(err)
	}
	var schemas []struct {
		Schema      string    `json:"schema"`
		Conclusions []*string `json:"conclusions"`
	}
	if err := json.Unmarshal(raw, &schemas); err != nil {
		t.Fatal(err)
	}
	documented := map[string]bool{"": true}
	for _, schema := range schemas {
		for _, value := range schema.Conclusions {
			if value != nil {
				documented[*value] = true
			}
		}
	}
	for value := range documented {
		want, named := documentedConclusions[value]
		if !named {
			t.Errorf("GitHub documents the conclusion %q, which has no class here", value)
			continue
		}
		conclusion, known := ParseConclusion(value)
		if !known {
			t.Errorf("ParseConclusion(%q) does not know the conclusion", value)
			continue
		}
		if got := conclusion.Class(); got != want {
			t.Errorf("the class of %q is %s, want %s", value, got, want)
		}
	}
	values := make([]string, 0, len(documented))
	for value := range documented {
		values = append(values, value)
	}
	slices.Sort(values)
	if len(values) != 12 {
		t.Errorf("GitHub documents %d conclusions and no conclusion (%q), want 11 and no conclusion", len(values)-1, values)
	}
	if conclusion, known := ParseConclusion("concluded_somehow"); known || conclusion.Class() != ClassFail {
		t.Errorf("an undocumented conclusion is known %v with class %s, want unknown with class %s", known, conclusion.Class(), ClassFail)
	}
}
