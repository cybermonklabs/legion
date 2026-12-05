package refs

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"
)

// TestSharedRepositoryNameTable holds ParseGitHubRepo to the table the web app's repository
// boxes are held to. Dispatch's web app reads the repository a person types in an issue's
// repository box, a project's default repository, an architecture source and the deploy
// repository by the rule `@legion/contracts` exports
// (packages/contracts/src/github-repository-names.ts), so a box refuses what the routes refuse
// before anything is sent. testdata/github-repository-names.json is the JSON copy of that
// module's GITHUB_REPOSITORY_NAMES, generated from it as the module says, and each row is a
// value passed to ParseGitHubRepo as it is, untrimmed, with the repository ParseGitHubRepo must
// answer, or null where it must refuse the value. So a change to this rule that the web's rule
// does not follow fails here, naming the row, where the table holds a row of the kind of value
// the change reads otherwise; no row holds a value the server reads more loosely than the web's
// rule (that module's comment names those). A table read with no accepted or no refused row
// proves nothing about one side of the rule, and fails as UNKNOWN.
func TestSharedRepositoryNameTable(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("testdata/github-repository-names.json")
	if err != nil {
		t.Fatalf("read the table: %v", err)
	}
	var rows []struct {
		Value      string `json:"value"`
		Repository *struct {
			Owner string `json:"owner"`
			Name  string `json:"name"`
		} `json:"repository"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&rows); err != nil {
		t.Fatalf("parse the table: %v", err)
	}
	accepted, refused := 0, 0
	for _, row := range rows {
		owner, name, err := ParseGitHubRepo(row.Value)
		if row.Repository == nil {
			refused++
			if err == nil {
				t.Errorf("ParseGitHubRepo(%q) = %q, %q, want a refusal", row.Value, owner, name)
			}
			continue
		}
		accepted++
		if err != nil {
			t.Errorf("ParseGitHubRepo(%q) refused it (%v), want %q, %q", row.Value, err, row.Repository.Owner, row.Repository.Name)
			continue
		}
		if owner != row.Repository.Owner || name != row.Repository.Name {
			t.Errorf("ParseGitHubRepo(%q) = %q, %q, want %q, %q", row.Value, owner, name, row.Repository.Owner, row.Repository.Name)
		}
	}
	if accepted == 0 || refused == 0 {
		t.Fatalf("UNKNOWN: the table holds %d accepted and %d refused rows, and needs at least one of each", accepted, refused)
	}
}
