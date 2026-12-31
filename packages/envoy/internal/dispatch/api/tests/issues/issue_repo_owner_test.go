//go:build testhooks

package issues_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func TestAnOwnerGitHubServesIsTakenThoughTheSignUpFormWouldRefuseIt(t *testing.T) {
	t.Parallel()
	for value, want := range map[string]string{
		"hello--world/x":               "hello--world/x",
		"foo--bar/x":                   "foo--bar/x",
		"mona-cat_octo/x":              "mona-cat_octo/x",
		"ArtOfCode-/x":                 "artofcode-/x",
		strings.Repeat("a", 39) + "/x": strings.Repeat("a", 39) + "/x",
	} {
		raw, _ := json.Marshal(value)
		repo, _, err := core.ParseIssueRepoForTest(raw, "repo", apicode.InvalidIssue)
		if err != nil || repo == nil || *repo != want {
			t.Errorf("parseIssueRepo(%q) = %v, %v, want %q", value, repo, err, want)
		}
	}
	for _, value := range []string{
		"_a/x",
		"-a/x",
		".a/x",
		strings.Repeat("a", 40) + "/x",
	} {
		raw, _ := json.Marshal(value)
		if repo, _, err := core.ParseIssueRepoForTest(raw, "repo", apicode.InvalidIssue); err == nil {
			t.Errorf("parseIssueRepo(%q) = %q, want it refused: GitHub serves no login of that name", value, *repo)
		}
	}
}
