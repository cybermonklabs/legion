package conflicts

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

func TestTheWorkersCommitRuleIsTheSharedOne(t *testing.T) {
	t.Parallel()
	if shaRule.String() != contracts.CommitIDPattern {
		t.Fatalf("the worker's commit rule is %q, want contracts.CommitIDPattern, %q", shaRule.String(), contracts.CommitIDPattern)
	}
}

func TestTheWorkerTakesACommitOfEitherObjectForm(t *testing.T) {
	t.Parallel()
	for sha, format := range map[string]string{
		strings.Repeat("ab", 20): "sha1",
		strings.Repeat("c7", 32): "sha256",
		strings.Repeat("a", 63):  "",
		strings.Repeat("C7", 32): "",
	} {
		got, err := parseCommit("base", sha)
		if format != "" && (err != nil || got != sha) {
			t.Errorf("parseCommit(%q) = %q, %v; want it taken", sha, got, err)
		}
		if format == "" && (err == nil || !strings.Contains(err.Error(), "base")) {
			t.Errorf("parseCommit(%q) = %q, %v; want a refusal naming base", sha, got, err)
		}
		if objectFormatOf(sha) != format {
			t.Errorf("objectFormatOf(%q) = %q, want %q", sha, objectFormatOf(sha), format)
		}
	}
}
