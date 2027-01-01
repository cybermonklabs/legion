package mentions

import (
	"encoding/json"
	"os"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

func TestTheReferenceGrammarAndTheMentionReaderReadTheKeyCases(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../testdata/cases/keys.json")
	if err != nil {
		t.Fatalf("read the key cases: %v", err)
	}
	var cases []struct {
		Input      string   `json:"input"`
		IssueKey   bool     `json:"issue_key"`
		ProjectKey bool     `json:"project_key"`
		InProse    []string `json:"in_prose"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil || len(cases) == 0 {
		t.Fatalf("read %d key cases: %v", len(cases), err)
	}
	for _, c := range cases {
		ref, ok := text.ParseRef("dispatch://"+c.Input, text.Origins{})
		if got := ok && ref.Kind == "issue" && ref.IssueKey == c.Input; got != c.IssueKey {
			t.Errorf("ParseRef(dispatch://%s) = %+v, %t: an issue's reference %t, want issue_key %t", c.Input, ref, ok, got, c.IssueKey)
		}
		ref, ok = text.ParseRef("dispatch://"+c.Input+"/component/web", text.Origins{})
		if got := ok && ref.Kind == "component" && ref.Project == c.Input; got != c.ProjectKey {
			t.Errorf("ParseRef(dispatch://%s/component/web) = %+v, %t: a component's reference %t, want project_key %t", c.Input, ref, ok, got, c.ProjectKey)
		}

		body := "See " + c.Input + "."
		located, err := Mentions(body, text.Origins{}, everyKeyResolver{})
		if err != nil {
			t.Fatalf("Mentions(%q): %v", body, err)
		}
		keys := []string{}
		for _, mention := range located {
			if mention.Kind == "issue" {
				keys = append(keys, mention.IssueKey)
			}
		}
		if !slices.Equal(keys, c.InProse) {
			t.Errorf("Mentions(%q) finds the keys %q, want in_prose %q", body, keys, c.InProse)
		}
	}
}

type everyKeyResolver struct{}

func (everyKeyResolver) Issues(keys []string) (map[string]bool, error) {
	found := make(map[string]bool, len(keys))
	for _, key := range keys {
		found[key] = true
	}
	return found, nil
}

func (everyKeyResolver) Questions() (map[string]text.Ref, error) { return nil, nil }

func (everyKeyResolver) Items([]Prefix) (map[int]string, error) { return nil, nil }
