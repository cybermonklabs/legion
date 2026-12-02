package vcs

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/refuse"
	"github.com/sjawhar/legion/tools/moves/internal/testrepo"
)

// run returns a Git diagnostic with its arguments and stderr in the same
// ASCII-only diagnostic form as the rest of the carry.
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
	if !strings.Contains(diagnostic, "git "+refuse.Paths(args)) {
		t.Fatalf("run did not quote Git arguments: %q", diagnostic)
	}
	if !strings.Contains(diagnostic, `: "`) || strings.HasSuffix(diagnostic, `: ""`) {
		t.Fatalf("run did not retain quoted Git stderr: %q", diagnostic)
	}
	if strings.Contains(diagnostic, missing) || !strings.Contains(diagnostic, refuse.Path(missing)) {
		t.Fatalf("run did not render the Git diagnostic as ASCII-only text: %q", diagnostic)
	}
}
