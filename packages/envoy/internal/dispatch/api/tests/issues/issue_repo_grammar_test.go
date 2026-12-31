//go:build testhooks

package issues_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func TestAnIssuesRepositoryIsRefusedUnlessGitHubCouldHoldIt(t *testing.T) {
	t.Parallel()
	for _, value := range []string{
		"x/..",
		"x/.",
		"-bad/x",
		"own%er/x",
		"owner/na me",
		"owner/" + strings.Repeat("a", 101),
		"acme/.git.git",
		"acme/...git.git",
	} {
		raw, _ := json.Marshal(value)
		if repo, _, err := core.ParseIssueRepoForTest(raw, "repo", apicode.InvalidIssue); err == nil {
			t.Errorf("parseIssueRepo(%q) = %q, want it refused: GitHub holds no repository of that name", value, *repo)
		}
	}
	for value, want := range map[string]string{
		"acme/widgets":                  "acme/widgets",
		"Acme/Widgets.git":              "acme/widgets",
		" Acme/Widgets.git\n":           "acme/widgets",
		"sjawhar/.knives-ledger":        "sjawhar/.knives-ledger",
		"a-b/c_d.e":                     "a-b/c_d.e",
		"o/" + strings.Repeat("a", 100): "o/" + strings.Repeat("a", 100),
	} {
		raw, _ := json.Marshal(value)
		repo, _, err := core.ParseIssueRepoForTest(raw, "repo", apicode.InvalidIssue)
		if err != nil || repo == nil || *repo != want {
			t.Errorf("parseIssueRepo(%q) = %v, %v, want %q", value, repo, err, want)
		}
	}
}
