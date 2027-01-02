//go:build testhooks

package delivery_test

import (
	"fmt"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// TestADeployOfAClosedRepositoryIsRefusedWithOneAnswer: VAULT, which bob does not see, alone names acme/vaulted. One refusal, which
// names no commit and asks GitHub nothing, answers each of bob's deploys there. Alice and the configured recorder are answered as
// before, and so is bob in HUB's acme/widgets, also at the commit of a pull request of VAULT's.
func TestADeployOfAClosedRepositoryIsRefusedWithOneAnswer(t *testing.T) {
	t.Parallel()
	const (
		open, closed = "acme/widgets", "acme/vaulted"
		vaultPull    = 907302
	)
	first, next, later, vaults, absent := fmt.Sprintf("%040d", 1), fmt.Sprintf("%040d", 2), fmt.Sprintf("%040d", 3), fmt.Sprintf("%040d", 4), fmt.Sprintf("%040d", 99)
	options, github := testserver.ResultsGitHubCountedOptions(t, map[string]bool{open: true, closed: true},
		map[string]bool{first: true, next: true, later: true, vaults: true}, "main", func(_, _ string) (int, string) { return http.StatusOK, "behind" })
	recorder := apitest.DeploysTokenService + "=" + apitest.DeploysTokenSession + "="
	options.DeployRecorderRows = testserver.MustDeployRecorderRows(t, recorder+closed+"=program")
	rig := testserver.NewBrokerTokenRigOn(t, options)
	presenter := testserver.NewBrokerCaller(t)
	rig.Broker.Says("the-recorder", apitest.DeploysOnlyToken(presenter.Jkt))
	apitest.SeedPeople(t, rig.Database, "alice", "bob")
	apitest.CreateTestProject(t, rig.Handler, "HUB", "VAULT")
	apitest.SeedExec(t, rig.Database, "the repositories of the projects",
		`update projects set default_repo = case key when 'HUB' then $1 else $2 end where key in ('HUB', 'VAULT')`, open, closed)
	issue := apitest.CreatedIssue(t, "file the work", apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "VAULT", "title": "The work", "force": true}, "alice")).Key
	apitest.WriteHeadOnBase(t, rig.Database, open, vaultPull, vaults, "open", issue, "main")

	start := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	body := func(repo, program, commit string, minute int, more map[string]any) map[string]any {
		fields := map[string]any{"repo": repo, "program": program, "commit": commit, "deployed_at": start.Add(time.Duration(minute) * time.Minute)}
		maps.Copy(fields, more)
		return fields
	}
	post := func(login string, fields map[string]any, status int) string {
		t.Helper()
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/deploys", fields, login)
		if response.Code != status {
			t.Fatalf("%s records %v: %d %s, want %d", login, fields, response.Code, response.Body, status)
		}
		return response.Body.String()
	}
	rows := func() (count int) {
		t.Helper()
		if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from deploys`).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}

	for _, repo := range []string{open, closed} {
		post("bob", body(repo, "program", first, 1, nil), http.StatusCreated)
	}
	apitest.SeedExec(t, rig.Database, "VAULT made private", `update projects set owner = 'alice', visibility = 'private' where key = 'VAULT'`)

	refusal := ""
	for _, refused := range []struct {
		name   string
		fields map[string]any
	}{
		{"a newer build", body(closed, "program", next, 5, nil)},
		{"the current build again", body(closed, "program", first, 1, nil)},
		{"an older build", body(closed, "program", next, 0, nil)},
		{"a build with a generation", body(closed, "program", next, 5, map[string]any{"generation": 7})},
		{"a commit that GitHub does not hold", body(closed, "program", absent, 5, nil)},
		{"the first build of a program", body(closed, "other", next, 5, nil)},
	} {
		beforeRows, beforeGitHub := rows(), len(github.Requests())
		answer := post("bob", refused.fields, http.StatusConflict)
		if refusal == "" {
			refusal = answer
		}
		if answer != refusal {
			t.Errorf("%s answers\n%s\nwant the answer of every other case\n%s", refused.name, answer, refusal)
		}
		if asked := len(github.Requests()) - beforeGitHub; asked != 0 {
			t.Errorf("%s asked GitHub %d times, want none", refused.name, asked)
		}
		if after := rows(); after != beforeRows {
			t.Errorf("%s left %d deploys, want %d", refused.name, after, beforeRows)
		}
	}
	if !strings.Contains(refusal, `"DEPLOY_NOT_NEWEST"`) || strings.Contains(refusal, first) {
		t.Errorf("the refusal is %s, want DEPLOY_NOT_NEWEST without the current build %s", refusal, first)
	}

	if answer := post("bob", body(open, "program", next, 0, nil), http.StatusConflict); !strings.Contains(answer, first) {
		t.Errorf("an older build in an open repository answers %s, want the current build %s", answer, first)
	}
	post("bob", body(open, "program", vaults, 5, nil), http.StatusCreated)
	post("bob", body(open, "program", next, 6, nil), http.StatusCreated)
	post("alice", body(closed, "program", next, 5, nil), http.StatusCreated)
	if response := rig.Serve(presenter.Presenting(t, http.MethodPost, "/api/v2/deploys", "the-recorder",
		body(closed, "program", later, 7, nil))); response.Code != http.StatusCreated {
		t.Errorf("the recorder's build: %d %s, want 201", response.Code, response.Body)
	}
	apitest.SeedExec(t, rig.Database, "the repository of HUB", `update projects set default_repo = $1 where key = 'HUB'`, closed)
	post("bob", body(closed, "program", next, 8, nil), http.StatusCreated)
}
