package delivery

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/citebody"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// TestSharedGitHubAddressTable holds citedIssues, through githubIssuePath and citesGitHubIssue,
// to the table Dispatch's web app reads a GitHub issue or pull-request address by. The web app
// reads every such address by the parser `@legion/contracts` exports
// (packages/contracts/src/github-addresses.ts), so a link, a card and the labels editor read an
// address as this reader does. testdata/github-addresses.json is the JSON copy of that module's
// GITHUB_ADDRESSES, generated from it as the module says, and each row is a whole address with
// what the parser reads it as: an issue, which citedIssues must credit as exactly that issue's
// canonical URL; a pull request, which it must credit nothing for, since it reads only issue
// paths; or null, a value it must credit nothing for. So a change to this reader that the
// parser does not follow fails here, naming the row. A table read with no issue, no pull-request
// or no refused row proves nothing about that kind, and fails as UNKNOWN.
//
// This test needs no database: citedIssues is a pure function of the body.
func TestSharedGitHubAddressTable(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("testdata/github-addresses.json")
	if err != nil {
		t.Fatalf("read the table: %v", err)
	}
	var rows []struct {
		Value   string `json:"value"`
		Address *struct {
			Kind   string `json:"kind"`
			Owner  string `json:"owner"`
			Name   string `json:"name"`
			Number int    `json:"number"`
		} `json:"address"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&rows); err != nil {
		t.Fatalf("parse the table: %v", err)
	}
	const repo = "acme/widgets"
	issues, pulls, refused := 0, 0, 0
	for _, row := range rows {
		want := []string{}
		switch {
		case row.Address == nil:
			refused++
		case row.Address.Kind == "issue":
			issues++
			want = []string{fmt.Sprintf("https://github.com/%s/%s/issues/%d", row.Address.Owner, row.Address.Name, row.Address.Number)}
		case row.Address.Kind == "pull":
			pulls++
		default:
			t.Errorf("row %q has the kind %q, which is neither issue nor pull", row.Value, row.Address.Kind)
			continue
		}
		if got := citedIssues(refs.Renames{}, repo, citebody.New(row.Value, nil)); !slices.Equal(got, want) {
			t.Errorf("citedIssues(%q, %q) = %q, want %q", repo, row.Value, got, want)
		}
	}
	if issues == 0 || pulls == 0 || refused == 0 {
		t.Fatalf("UNKNOWN: the table holds %d issue, %d pull-request and %d refused rows, and needs at least one of each", issues, pulls, refused)
	}
}
