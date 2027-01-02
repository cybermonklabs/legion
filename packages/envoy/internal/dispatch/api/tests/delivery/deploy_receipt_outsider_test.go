//go:build testhooks

package delivery_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func TestAnOutsiderFindsNoWordOfAPrivateProjectInTheKeyedDeployRead(t *testing.T) {
	t.Parallel()
	const pull = 907201
	rig := newReceiptRig(t, true)
	apitest.SeedPeople(t, rig.Database, "alice", "bob")
	apitest.CreateTestProject(t, rig.Handler, "VAULT")
	issue := apitest.CreatedIssue(t, "file Quokka ledger", apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "VAULT", "title": "Quokka ledger", "force": true}, "alice")).Key
	commit := fmt.Sprintf("%040d", pull)
	apitest.WriteHeadOnBase(t, rig.Database, receiptRepo, pull, commit, "open", issue, "main")
	apitest.SeedExec(t, rig.Database, "the pull request's title", `update pull_request_heads set title = 'feat: narwhal export' where number = $1`, pull)
	rig.post(receiptSession, receiptBody(receiptProgram, commit, "vault-apply", appliedHoursAgo(1)), http.StatusCreated)

	targets := []string{
		"/api/v1/deploys?repo=example-org%2Fdeployment" + receiptQuery(receiptProgram, "vault-apply"),
		"/api/v2/deploys?repo=example-org%2Fdeployment" + receiptQuery(receiptProgram, "vault-apply"),
	}
	markers := []string{"VAULT", "Quokka", "narwhal"}
	read := func(login string) map[string]string {
		t.Helper()
		answers := map[string]string{}
		for _, target := range targets {
			response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, target, nil, login)
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s as %s = %d %s, want 200", target, login, response.Code, response.Body)
			}
			answers[target] = withoutClock(response.Body.Bytes())
		}
		return answers
	}
	same := func(what string, got, want map[string]string) {
		t.Helper()
		for _, target := range targets {
			if got[target] != want[target] {
				t.Errorf("%s: %s is\n%s\nwant\n%s", what, target, got[target], want[target])
			}
		}
	}

	before := read("alice")
	for _, target := range targets {
		if !strings.Contains(before[target], commit) || !strings.Contains(before[target], `"record_key":"vault-apply"`) {
			t.Fatalf("GET %s answers alice no row of commit %s with its receipt: %s", target, commit, before[target])
		}
	}
	same("bob before VAULT is private", read("bob"), before)

	apitest.SeedExec(t, rig.Database, "VAULT made private", `update projects set owner = 'alice', visibility = 'private' where key = 'VAULT'`)
	same("alice once VAULT is private", read("alice"), before)
	for target, body := range read("bob") {
		if fields := apitest.LeakedFields(body, markers, apitest.SightCall{}); len(fields) > 0 {
			t.Errorf("GET %s shows bob %q of VAULT's in %s", target, apitest.HeldMarkers(markers, apitest.SightCall{}, body), strings.Join(fields, ", "))
		}
		if !strings.Contains(body, commit) || !strings.Contains(body, `"record_key":"vault-apply"`) {
			t.Errorf("GET %s no longer answers bob the row of commit %s: %s", target, commit, body)
		}
	}
}

// TestADeployOfAClosedRepositoryIsReadByItsProjectsAlone: VAULT alone names the repository. Once VAULT is private, bob, whom its
// list does not name, is answered as for a repository with no deploys, by the list and by the key of a receipt. Alice, whom it
// names, is answered what she was before, and so is bob once DPLY, which he sees, has the repository too.
func TestADeployOfAClosedRepositoryIsReadByItsProjectsAlone(t *testing.T) {
	t.Parallel()
	rig := newReceiptRig(t, true)
	apitest.SeedPeople(t, rig.Database, "alice", "bob")
	apitest.CreateTestProject(t, rig.Handler, "VAULT")
	apitest.SeedExec(t, rig.Database, "the repository moved from DPLY to VAULT",
		`update projects set default_repo = case key when 'VAULT' then $1 end where key in ('VAULT', 'DPLY')`, receiptRepo)
	rig.post(receiptSession, receiptBody(receiptProgram, fmt.Sprintf("%040d", 907202), "closed-apply", appliedHoursAgo(1)), http.StatusCreated)

	targets := map[string]string{
		"/api/v1/deploys?repo=example-org%2Fdeployment":                                                `"deploys":[]`,
		"/api/v2/deploys?repo=example-org%2Fdeployment":                                                `"items":[]`,
		"/api/v1/deploys?repo=example-org%2Fdeployment" + receiptQuery(receiptProgram, "closed-apply"): `"deploys":[]`,
		"/api/v2/deploys?repo=example-org%2Fdeployment" + receiptQuery(receiptProgram, "closed-apply"): `"items":[]`,
	}
	read := func(login, target string) string {
		t.Helper()
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, target, nil, login)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s as %s = %d %s, want 200", target, login, response.Code, response.Body)
		}
		return withoutClock(response.Body.Bytes())
	}
	before := map[string]string{}
	for target, none := range targets {
		before[target] = read("bob", target)
		if strings.Contains(before[target], none) {
			t.Fatalf("GET %s answers bob no deploy while VAULT is public: %s", target, before[target])
		}
	}

	apitest.SeedExec(t, rig.Database, "VAULT made private", `update projects set owner = 'alice', visibility = 'private' where key = 'VAULT'`)
	for target, none := range targets {
		if got := read("bob", target); !strings.Contains(got, none) {
			t.Errorf("GET %s answers bob %s, want %s", target, got, none)
		}
		if got := read("alice", target); got != before[target] {
			t.Errorf("GET %s answers alice\n%s\nwant\n%s", target, got, before[target])
		}
	}
	apitest.SeedExec(t, rig.Database, "the repository of DPLY", `update projects set default_repo = $1 where key = 'DPLY'`, receiptRepo)
	for target := range targets {
		if got := read("bob", target); got != before[target] {
			t.Errorf("GET %s answers bob, whose project DPLY has the repository too,\n%s\nwant\n%s", target, got, before[target])
		}
	}
}
