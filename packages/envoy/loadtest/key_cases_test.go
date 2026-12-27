package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

type keyCase struct {
	Input      string `json:"input"`
	IssueKey   bool   `json:"issue_key"`
	ProjectKey bool   `json:"project_key"`
}

func readKeyCases(t *testing.T) []keyCase {
	t.Helper()
	raw, err := os.ReadFile("../internal/dispatch/text/testdata/cases/keys.json")
	if err != nil {
		t.Fatalf("read the key cases: %v", err)
	}
	var cases []keyCase
	if err := json.Unmarshal(raw, &cases); err != nil || len(cases) == 0 {
		t.Fatalf("read %d key cases: %v", len(cases), err)
	}
	return cases
}

func TestTheIssueListRunReadsTheKeyCases(t *testing.T) {
	t.Parallel()
	corpus := filepath.Join(t.TempDir(), "issue-list-corpus.json")
	takes := func(project, key string) (bool, string) {
		raw, err := json.Marshal(map[string]any{"largest_project": project, "keys": []string{"INFRA-1", key}})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(corpus, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		said, err := exec.CommandContext(t.Context(), "bash", "job/issue-list-run.sh", "kinds-corpus", corpus).CombinedOutput()
		return err == nil, string(said)
	}
	for _, c := range readKeyCases(t) {
		if took, said := takes(c.Input, "INFRA-1"); took != c.ProjectKey {
			t.Errorf("kinds-corpus with the largest project %q: taken %t, want project_key %t: %s", c.Input, took, c.ProjectKey, said)
		}
		if took, said := takes("INFRA", c.Input); took != c.IssueKey {
			t.Errorf("kinds-corpus with the key %q: taken %t, want issue_key %t: %s", c.Input, took, c.IssueKey, said)
		}
	}
}

func TestTheIssueListRunRefusesACorpusThatListsNoKeys(t *testing.T) {
	t.Parallel()
	for _, corpus := range []string{
		`{"largest_project":"INFRA\n","keys":["INFRA-1"]}`,
		`{"largest_project":"INFRA","keys":["INFRA-1\n"]}`,
		`{"largest_project":"INFRA","keys":["INFRA-1,CORE-2"]}`,
		`{"largest_project":"INFRA","keys":["INFRA-1",7]}`,
		`{"largest_project":"INFRA","keys":"INFRA-1"}`,
		`{"largest_project":"INFRA","keys":{"a":"INFRA-1"}}`,
		`{"largest_project":"INFRA","keys":[]}`,
		`{"largest_project":"INFRA"}`,
		`{"largest_project":["INFRA"],"keys":["INFRA-1"]}`,
		`{"keys":["INFRA-1"]}`,
		`["INFRA-1"]`,
		`{"largest_project":"INFRA","keys":["INFRA-1"]} {"largest_project":"INFRA","keys":["INFRA-1"]}`,
		`INFRA-1`,
		``,
	} {
		path := filepath.Join(t.TempDir(), "issue-list-corpus.json")
		if err := os.WriteFile(path, []byte(corpus), 0o600); err != nil {
			t.Fatal(err)
		}
		run := exec.CommandContext(t.Context(), "bash", "job/issue-list-run.sh", "kinds-corpus", path)
		said, _ := run.CombinedOutput()
		if run.ProcessState.ExitCode() != 1 || !strings.Contains(string(said), path+" ") {
			t.Errorf("kinds-corpus with %q exits %d, want 1 and a line that names the file: %s", corpus, run.ProcessState.ExitCode(), said)
		}
	}
}

func TestTheLoadTestReadsTheKeyCases(t *testing.T) {
	dir := t.TempDir()
	absent := filepath.Join(dir, "absent.plan.json")
	for _, c := range readKeyCases(t) {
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
