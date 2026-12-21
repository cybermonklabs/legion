package githubapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/githubtest"
)

// repositoryNameTable is the JSON copy of @legion/contracts' GITHUB_REPOSITORY_NAMES, which
// refs' TestSharedRepositoryNameTable holds ParseGitHubRepo to. The target names it in its data
// through refs' reads_contracts.
const repositoryNameTable = "../refs/testdata/github-repository-names.json"

// proxyNameCases is each name the proxy's name tests drive: the rows of the shared table
// (githubtest.NameCases), then every row of repositoryNameTable, refused where refs must refuse
// it. Reading refs' own table means a class of names it gains reaches the proxy too, rather than
// waiting for a row copied by hand. A read of it with no accepted or no refused row proves
// nothing about one side of the rule, and fails.
func proxyNameCases(t *testing.T) []githubtest.NameCase {
	t.Helper()
	raw, err := os.ReadFile(repositoryNameTable)
	if err != nil {
		t.Fatalf("read %s: %v", repositoryNameTable, err)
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
		t.Fatalf("parse %s: %v", repositoryNameTable, err)
	}
	cases := githubtest.NameCases(t)
	accepted, refused := 0, 0
	for _, row := range rows {
		if row.Repository == nil {
			refused++
		} else {
			accepted++
		}
		cases = append(cases, githubtest.NameCase{Raw: row.Value, Refused: row.Repository == nil})
	}
	if accepted == 0 || refused == 0 {
		t.Fatalf("UNKNOWN: %s holds %d accepted and %d refused rows, and needs at least one of each", repositoryNameTable, accepted, refused)
	}
	return cases
}

// pullPath is the proxy's path of pull request 7 of raw, each of raw's '/'-separated pieces
// escaped, so a space, '#' or a byte past ASCII reaches the proxy, which reads the decoded path,
// as raw writes it. A name of GitHub's characters escapes to itself.
func pullPath(raw string) string {
	pieces := strings.Split(raw, "/")
	for i, piece := range pieces {
		pieces[i] = url.PathEscape(piece)
	}
	return "repos/" + strings.Join(pieces, "/") + "/pulls/7"
}

func TestTheProxyRefusesEveryNameTheSharedRuleRefusesBeforeAnyTokenLookup(t *testing.T) {
	for _, name := range proxyNameCases(t) {
		if !name.Refused {
			continue
		}
		t.Run(name.Raw, func(t *testing.T) {
			client, fake := newProxyRig(t)
			got := cacheRequest(client, newResponseCache(), pullPath(name.Raw))
			if got.Code != http.StatusNotFound || errorCode(t, got) != "GITHUB_PATH_REFUSED" {
				t.Errorf("status %d body %s, want 404 GITHUB_PATH_REFUSED", got.Code, got.Body.String())
			}
			if lookups := fake.lookedUp(); lookups != 0 {
				t.Errorf("made %d token lookups, want 0", lookups)
			}
		})
	}
}

// Each name the shared rule accepts passes the proxy as it was asked: its installation is looked
// up and GitHub is read at that name, not refused or answered with another error.
func TestEachAcceptedNameOfTheSharedTablePassesTheProxy(t *testing.T) {
	accepted := 0
	for _, name := range proxyNameCases(t) {
		if name.Refused {
			continue
		}
		accepted++
		t.Run(name.Raw, func(t *testing.T) {
			client, fake := newProxyRig(t)
			fake.installations[name.Raw] = 11
			got := cacheRequest(client, newResponseCache(), pullPath(name.Raw))
			if got.Code != http.StatusOK || got.Body.String() != `{"state":"open","title":"Ship it"}` {
				t.Errorf("status %d body %s, want GitHub's 200 answer", got.Code, got.Body.String())
			}
			if lookups := fake.lookedUp(); lookups != 1 {
				t.Errorf("made %d installation lookups, want 1", lookups)
			}
			want := "GET /repos/" + name.Raw + "/pulls/7 "
			if reads := fake.seen(); len(reads) != 1 || !strings.HasPrefix(reads[0], want) {
				t.Errorf("GitHub reads %q, want one starting %q", reads, want)
			}
		})
	}
	if accepted == 0 {
		t.Fatal("the name tables hold no accepted name")
	}
}
