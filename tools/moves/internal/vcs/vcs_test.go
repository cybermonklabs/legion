package vcs

import (
	"context"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/tools/moves/internal/testrepo"
)

func TestRunQuotesGitArgumentsAndStderr(t *testing.T) {
	testrepo.Isolate(t)
	dir := testrepo.Init(t, map[string]string{"f.txt": "f\n"})
	const missing = "ordinary name café"
	args := []string{"show", "--no-patch", missing}

	_, err := run(context.Background(), dir, "git", args...)
	if err == nil {
		t.Fatal("run succeeded for a missing Git revision")
	}
	diagnostic := err.Error()
	if !strings.HasPrefix(diagnostic, `git "show", "--no-patch", "ordinary name caf\u00e9":`) {
		t.Fatalf("run did not quote Git arguments with ASCII escapes: %q", diagnostic)
	}
	if strings.Count(diagnostic, `ordinary name caf\u00e9`) != 2 {
		t.Fatalf("run did not also escape the revision in Git stderr: %q", diagnostic)
	}
	if strings.Contains(diagnostic, missing) {
		t.Fatalf("run did not render the Git diagnostic as ASCII-only text: %q", diagnostic)
	}
}
