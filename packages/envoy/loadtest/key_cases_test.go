package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestTheLoadTestReadsTheKeyCases reads the shared key cases
// (internal/dispatch/text/testdata/cases/keys.json) through the load test's two readings of a
// key: the replay's fetch takes an input as a key of the project before its last hyphen, and reads
// its number, exactly where the input's issue_key column says it is a whole issue key
// (issueNumber), and loop-seed-write refuses an input as -project exactly where its project_key
// column says it is no project key, before it reads its plan.
func TestTheLoadTestReadsTheKeyCases(t *testing.T) {
	raw, err := os.ReadFile("../internal/dispatch/text/testdata/cases/keys.json")
	if err != nil {
		t.Fatalf("read the key cases: %v", err)
	}
	var cases []struct {
		Input      string `json:"input"`
		IssueKey   bool   `json:"issue_key"`
		ProjectKey bool   `json:"project_key"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil || len(cases) == 0 {
		t.Fatalf("read %d key cases: %v", len(cases), err)
	}
	dir := t.TempDir()
	absent := filepath.Join(dir, "absent.plan.json")
	for _, c := range cases {
		project := c.Input
		if dash := strings.LastIndexByte(c.Input, '-'); dash >= 0 {
			project = c.Input[:dash]
		}
		n, err := issueNumber(project, c.Input)
		if read := err == nil; read != c.IssueKey || read && project+"-"+strconv.Itoa(n) != c.Input {
			t.Errorf("issueNumber(%q, %q) = %d, %v, want issue_key %t and the key again from its number", project, c.Input, n, err, c.IssueKey)
		}

		err = runLoopSeedWrite([]string{"-plan", absent, "-out", filepath.Join(dir, "loopseed.meta.json"), "-project", c.Input})
		if err == nil {
			t.Fatalf("loop-seed-write -project %q with a plan that is not there answered no error", c.Input)
		}
		if refused := strings.Contains(err.Error(), "is not a project key"); refused == c.ProjectKey {
			t.Errorf("loop-seed-write -project %q: %v, want it refused as no project key: %t (project_key %t)", c.Input, err, !c.ProjectKey, c.ProjectKey)
		}
	}
}
