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

// TestSharedGitHubAddressTable holds citedIssues, through githubIssuePath, citesGitHubIssue and
// githubBareReference, to the table Dispatch's web app reads a GitHub issue or pull-request
// address by. The web app reads every such address by the parser `@legion/contracts` exports
// (packages/contracts/src/github-addresses.ts), so a link, a card and the labels editor read an
// address as this reader does. testdata/github-addresses.json is the JSON copy of that module's
// GITHUB_ADDRESSES, generated from it as the module says, and each row is a whole address with
// what the parser reads it as: an issue, which citedIssues must credit as exactly that issue's
// canonical URL; a pull request, which it must credit nothing for, since it reads only issue
// paths and bare #N references and the parser refuses a bare #N reference; or null, a value the
// parser refuses. This reader reads a refused value as written, and credits some, such as
// `https://github.com/o/r/issues/7/../8`, for the issue paths and bare #N references (of
// acme/widgets, repo) it finds in them: such a row lists in `cited` the canonical URL of each
// issue citedIssues must credit, in its order, two for
// `https://github.com/o/r/issues/7?u=https://github.com/o/r/issues/8` and
// `https://github.com/o/r/issues/7?x=#12`, while for a refused row with no `cited` it must
// credit nothing. A `cited` that lists nothing fails. A row the parser reads as an address and
// that names a `cited` fails, since this reader credits such a row as its own address or not at
// all; that holds because it credits only github.com issue paths (citesGitHubIssue) and bare #N
// references (githubBareReference) wherever they stand, and the parser refuses a value whose
// query or fragment holds another github.com or a bare #N reference, the only places another
// citation could stand in an address the parser reads. So a change to this reader that the
// parser does not follow fails here, naming the row. A table read with no issue, no
// pull-request or no refused row proves nothing about that kind, and fails as UNKNOWN.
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
		if row.Cited != nil && len(row.Cited) == 0 {
			t.Errorf("row %q names an empty `cited`, which a row lists an issue in or leaves out", row.Value)
			continue
		}
		want := []string{}
		switch {
		case row.Address == nil:
			refused++
			if len(row.Cited) > 0 {
				want = row.Cited
			}
		case len(row.Cited) > 0:
			t.Errorf("row %q is read as a %s and names the citations %q, which only a refused row may name", row.Value, row.Address.Kind, row.Cited)
			continue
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
