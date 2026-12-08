package delivery

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery/citebody"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
)

// TestSharedGitHubAddressTable holds citedIssues, through githubIssuePath, citesGitHubIssue and
// githubBareReference, to the table Dispatch's web app reads a GitHub issue or pull-request
// address by. The web app's issue links, cards and labels editor read such an address by the
// parser `@legion/contracts` exports (packages/contracts/src/github-addresses.ts).
// testdata/github-addresses.json is the JSON copy of that module's GITHUB_ADDRESSES, generated
// from it as the module says, and each row is one whole value, which in one row has a tab and a
// line feed at its ends that are no part of the address, with what the parser reads it as:
// an issue, which citedIssues must credit as exactly that issue's canonical URL; a pull request,
// which it must credit nothing for: this reader credits only github.com issue paths and bare #N
// references, and the parser refuses a value that holds a bare #N reference, or a github.com in
// its query or fragment, such as `https://github.com/o/r/pull/7#github.com/o/r/issues/8`, whose
// fragment holds an issue path; or null, a value the parser refuses. This reader reads a refused
// value as written, and credits some, such as `https://github.com/o/r/issues/7/../8`, for the
// issue paths and bare #N references (of acme/widgets, repo) it finds in them: such a row lists
// in `cited` the canonical URL of each issue citedIssues must credit, in its order, two for
// `https://github.com/o/r/issues/7?u=https://github.com/o/r/issues/8` and
// `https://github.com/o/r/issues/7?x=#12`, while for a refused row with no `cited` it must
// credit nothing. So a change to this reader that the parser does not follow fails here, naming
// the row, where the table holds a row of the kind of value the change reads otherwise; no row
// holds one of the three spellings that module's comment names alone, and the one port number a
// row holds is 443. A table read with no issue, no pull-request or no refused row proves nothing
// about that kind, and fails as UNKNOWN.
//
// This test needs no database: citedIssues is a pure function of its arguments.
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
		Cited []string `json:"cited"`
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
			want = row.Cited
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
