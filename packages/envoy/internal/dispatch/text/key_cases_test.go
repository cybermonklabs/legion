package text

import (
	"encoding/json"
	"os"
	"testing"
)

type keyCase struct {
	Input      string `json:"input"`
	IssueKey   bool   `json:"issue_key"`
	ProjectKey bool   `json:"project_key"`
}

func readKeyCases(t *testing.T) []keyCase {
	t.Helper()
	raw, err := os.ReadFile("testdata/cases/keys.json")
	if err != nil {
		t.Fatalf("read the key cases: %v", err)
	}
	var cases []keyCase
	if err := json.Unmarshal(raw, &cases); err != nil || len(cases) == 0 {
		t.Fatalf("read %d key cases: %v", len(cases), err)
	}
	return cases
}

func TestTheKeyReadersReadTheKeyCases(t *testing.T) {
	t.Parallel()
	for _, c := range readKeyCases(t) {
		if got := IsIssueKey(c.Input); got != c.IssueKey {
			t.Errorf("IsIssueKey(%q) = %t, want issue_key %t", c.Input, got, c.IssueKey)
		}
		if got := IssueKeyPrefix(c.Input) == len(c.Input); got != c.IssueKey {
			t.Errorf("IssueKeyPrefix(%q) = %d, the whole input %t, want issue_key %t", c.Input, IssueKeyPrefix(c.Input), got, c.IssueKey)
		}
		if got := IsProjectKey(c.Input); got != c.ProjectKey {
			t.Errorf("IsProjectKey(%q) = %t, want project_key %t", c.Input, got, c.ProjectKey)
		}
	}
}
