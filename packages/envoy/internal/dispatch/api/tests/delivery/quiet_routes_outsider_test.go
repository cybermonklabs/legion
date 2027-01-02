//go:build testhooks

package delivery_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var clockTimes = regexp.MustCompile(`"(from|to|computed_at|made_at)":"[^"]*"`)

func withoutClock(body json.RawMessage) string {
	return clockTimes.ReplaceAllString(string(body), `"$1":"now"`)
}

// TestAnOutsiderFindsNoWordOfAPrivateProjectOnTheQuietDeliveryRoutes: a deploy, a label write and the
// decisions of the merge window belong to a pull request of VAULT's, those that a push and those that
// a change of its issue in Dispatch caused; it stands past the cap of the merge queue, a CI reconcile
// pass stopped at it, and the delivery settings' last error names its issue. Once VAULT is private,
// alice, whom its list names, is answered on each route what she was answered before, byte for byte
// but for the time of the read, and bob, whom it does not name, is answered no word of VAULT's: not
// its key, nor the title of the issue or of the pull request. He still learns whether there is an error.
// The number and the commit may stay. An agent of alice's whose token from the broker names HUB alone
// is answered bob's bytes. While VAULT is public all are answered the same bytes. Alice is shown
// VAULT's key in the last error alone: on the other routes the test guards against a later field that
// holds one.
func TestAnOutsiderFindsNoWordOfAPrivateProjectOnTheQuietDeliveryRoutes(t *testing.T) {
	t.Parallel()
	const (
		repo, day          = "acme/widgets", "2026-12-07"
		vaultPull, hubPull = 907101, 907102
	)
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
		DeliveryTestOptions: apitest.DeliveryTestOptions{MergeWindowRepos: []string{repo}, MergeWindowQueueCaps: mergewindow.QueueCaps{repo: 1}},
	})
	apitest.SeedHubSettings(t, rig.Database)
	apitest.SeedPeople(t, rig.Database, "alice", "bob")
	apitest.CreateTestProject(t, rig.Handler, "HUB", "VAULT")
	apitest.SeedExec(t, rig.Database, "the repository the merge window serves", `insert into merge_window_repositories
		(repo, default_branch, base_sha, required_checks, read_at, github_readiness_complete_at) values ($1, 'main', 'base', $2, now(), now())`, repo, []string{checknames.MergeWindowCheck})
	for _, pull := range []struct {
		number                int
		project, issue, title string
	}{{vaultPull, "VAULT", "Quokka ledger", "narwhal export"}, {hubPull, "HUB", "Plum harvest", "plum jam"}} {
		commit := fmt.Sprintf("%040d", pull.number)
		issue := apitest.CreatedIssue(t, "file "+pull.issue, apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": pull.project, "title": pull.issue, "force": true}, "alice")).Key
		apitest.WriteHeadOnBase(t, rig.Database, repo, pull.number, commit, "open", issue, "main")
		apitest.SeedExec(t, rig.Database, "the pull request's title", `update pull_request_heads set title = $1 where number = $2`, "feat: "+pull.title, pull.number)
		if response := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/deploys", map[string]any{
			"repo": repo, "program": fmt.Sprintf("program-%d", pull.number), "commit": commit,
		}, "alice"); response.Code != http.StatusCreated {
			t.Fatalf("record the deploy of #%d: %d %s", pull.number, response.Code, response.Body)
		}
		apitest.SeedExec(t, rig.Database, "a decision of the merge window", `insert into merge_window_events
			(repo, number, head, kind, source, source_id, event_at, decided_at, verdict, changed, holders, mergeable)
			values ($1, $2, $3, 'push', 'github', $3, '2026-12-07T10:00:00Z', '2026-12-07T10:00:05Z', 'held', true,
				'[{"number":907101,"head":"head-907101"}]', 'MERGEABLE')`, repo, pull.number, commit)
		apitest.SeedExec(t, rig.Database, "a label write of the merge window", `insert into merge_window_label_writes
			(repo, number, head, action, written_at, outcome) values ($1, $2, $3, 'add', '2026-12-07T10:00:06Z', 'written')`, repo, pull.number, commit)
		if response := apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{
			"priority": 1, "external_links": []map[string]string{{"url": fmt.Sprintf("https://github.com/%s/pull/%d", repo, pull.number), "kind": "github_pr"}},
		}, "alice"); response.Code != http.StatusOK {
			t.Fatalf("give %s a priority and its pull request: %d %s", issue, response.Code, response.Body)
		}
		apitest.SeedExec(t, rig.Database, "a change of the issue's design gate", `insert into design_gate_changes (issue) values ($1)`, issue)
	}
	apitest.SeedExec(t, rig.Database, "the journal's pass over what changed in Dispatch", `select merge_window_journal_claimed_dispatch_changes('{}'::text[])`)
	apitest.SeedExec(t, rig.Database, "the day of those changes", `update merge_window_events set event_at = '2026-12-07T11:00:00Z' where source = 'dispatch'`)
	pass := apitest.EndedCIPass(t, rig.Database, uuid.NewString(), time.Minute, "complete")
	apitest.SeedExec(t, rig.Database, "the pull request the pass stopped at", `update ci_reconcile_passes set cursor_from = $1, cursor_number = $1 where id = $2`, vaultPull, pass)

	apitest.SeedExec(t, rig.Database, "the last error and event of the deliveries", `update delivery_settings set last_error = $1, last_event_at = now()`,
		fmt.Sprintf("record issue.deployed for %s#%d on VAULT-1: no such session", repo, vaultPull))

	vaultCommit, hubCommit := fmt.Sprintf("%040d", vaultPull), fmt.Sprintf("%040d", hubPull)
	apitest.SeedExec(t, rig.Database, "a merge queue past its cap", `insert into merge_bot_queue_reads (repo, read_at, groups, entries) values ($1, now(), $2, $3)`, repo,
		fmt.Sprintf(`[{"group_sha": "group-1", "entries": [{"number": %d, "head": %q, "position": 1}]}, {"entries": [{"number": %d, "head": %q, "position": 2}]}]`,
			hubPull, hubCommit, vaultPull, vaultCommit),
		fmt.Sprintf(`[{"number": %d, "head": %q, "group": "group-1", "position": 1, "state": "AWAITING_CHECKS"}, {"number": %d, "head": %q, "position": 2, "state": "QUEUED"}]`,
			hubPull, hubCommit, vaultPull, vaultCommit))
	passRow := fmt.Sprintf(`"id":%d,`, pass)
	routes := map[string][]string{
		"/api/v1/deploys?repo=" + repo:                                {vaultCommit, hubCommit},
		"/api/v2/deploys?repo=" + repo:                                {vaultCommit, hubCommit},
		"/api/v2/merge-window/decisions?repo=" + repo + "&day=" + day: {`"kind":"push"`, `"kind":"rank"`, `"kind":"issue_link"`, `"kind":"design_gate"`, vaultCommit, hubCommit},
		"/api/v2/merge-window/labels?repo=" + repo + "&day=" + day:    {vaultCommit, hubCommit},
		"/api/v1/merge-window/repos/" + repo + "/tail":                {`"remove":[{"place":2,`, vaultCommit, hubCommit},
		"/api/v2/ci-reconcile-passes":                                 {passRow},
		"/api/v1/settings/delivery":                                   {"on VAULT-1: no such session", `"last_event_at":"`, `"last_error":"`},
		"/api/v2/settings/delivery":                                   {"on VAULT-1: no such session", `"last_event_at":"`, `"last_error":"`},
	}
	markers := []string{"VAULT", "Quokka", "narwhal", "no such session"}
	const agentToken = "a-token-of-alices-agent"
	caller := testserver.NewBrokerCaller(t)
	scoped := apitest.PersonScopedTokenAnswer(caller.Jkt)
	scoped.Projects = []string{"HUB"}
	rig.Broker.Says(agentToken, scoped)
	person := func(login string) func(target string) *http.Request {
		return func(target string) *http.Request {
			t.Helper()
			return apitest.NewDispatchRequest(t, http.MethodGet, target, nil, login)
		}
	}
	alice, bob := person("alice"), person("bob")
	agent := func(target string) *http.Request {
		t.Helper()
		return caller.Presenting(t, http.MethodGet, target, agentToken, nil)
	}
	read := func(request func(target string) *http.Request) map[string]string {
		t.Helper()
		answers := map[string]string{}
		for target := range routes {
			response := httptest.NewRecorder()
			rig.Handler.ServeHTTP(response, request(target))
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s = %d %s, want 200", target, response.Code, response.Body)
			}
			answers[target] = withoutClock(response.Body.Bytes())
		}
		return answers
	}
	same := func(what string, got, want map[string]string) {
		t.Helper()
		for target := range routes {
			if got[target] != want[target] {
				t.Errorf("%s: %s is\n%s\nwant\n%s", what, target, got[target], want[target])
			}
		}
	}
	makeVault := func(visibility string) {
		t.Helper()
		apitest.SeedExec(t, rig.Database, "VAULT made "+visibility, `update projects set owner = 'alice', visibility = $1 where key = 'VAULT'`, visibility)
	}

	before := read(alice)
	for target, rows := range routes {
		for _, row := range rows {
			if !strings.Contains(before[target], row) {
				t.Fatalf("GET %s answers alice no row with %s: %s", target, row, before[target])
			}
		}
	}
	same("bob before VAULT is private", read(bob), before)
	same("alice's agent before VAULT is private", read(agent), before)

	makeVault("private")
	same("alice once VAULT is private", read(alice), before)
	outside := read(bob)
	same("alice's agent once VAULT is private", read(agent), outside)
	for target, body := range outside {
		if fields := apitest.LeakedFields(body, markers, apitest.SightCall{}); len(fields) > 0 {
			t.Errorf("GET %s shows bob %q of VAULT's in %s", target, apitest.HeldMarkers(markers, apitest.SightCall{}, body), strings.Join(fields, ", "))
		}
		if row := routes[target][len(routes[target])-1]; !strings.Contains(body, row) {
			t.Errorf("GET %s no longer answers bob the row with %s: %s", target, row, body)
		}
		if strings.HasSuffix(target, "/settings/delivery") && (!strings.Contains(body, `"last_error":"The last delivery reconcile failed."`) || !strings.Contains(body, `"last_event_at":null`)) {
			t.Errorf("GET %s does not answer bob that the last reconcile failed, and no time of the last event: %s", target, body)
		}
	}

	makeVault("public")
	same("bob once VAULT is public again", read(bob), before)

	makeVault("private")
	apitest.SeedExec(t, rig.Database, "the deliveries read without an error", `update delivery_settings set last_error = null`)
	for target, body := range read(bob) {
		if strings.HasSuffix(target, "/settings/delivery") && !strings.Contains(body, `"last_error":null`) {
			t.Errorf("GET %s answers bob an error where there is none: %s", target, body)
		}
	}
}

// TestAnOutsiderFindsNoWordOfAPrivateProjectOnTheQuietDeliveryRoutesThroughItsAgent: an agent that works
// for VAULT was the last to change the delivery settings, with a token of alice's that names no project.
// Alice, whom VAULT's list names, reads the title, the folder, the machine and the terminal of its session
// there, before and after VAULT is private. Once it is, bob, whom the list does not name, and an agent of
// alice's whose token names HUB alone read the same settings without any of the four. While VAULT is
// public all read the same. The same holds, with VAULT's key as a fifth, where the row itself names VAULT
// and nothing else ties the agent to it. The route takes no token that would leave such a row, so the test
// writes it.
func TestAnOutsiderFindsNoWordOfAPrivateProjectOnTheQuietDeliveryRoutesThroughItsAgent(t *testing.T) {
	t.Parallel()
	const agentToken, writer = "a-token-of-alices-agent", "ses_0123456789ab"
	origin := model.ActorOrigin{SessionTitle: "Okapi notes", Cwd: "/srv/numbat", Machine: "civet-box", Tmux: "genet-pane"}
	words := []string{origin.SessionTitle, origin.Cwd, origin.Machine, origin.Tmux}
	rig := testserver.NewBrokerTokenRigOn(t, testserver.ArchitectureAppOptions(t, apitest.DeliverySettingsGitHub()))
	apitest.SeedPeople(t, rig.Database, "alice", "bob")
	apitest.CreateTestProject(t, rig.Handler, "HUB", "VAULT")
	caller := testserver.NewBrokerCaller(t)
	scoped := apitest.PersonScopedTokenAnswer(caller.Jkt)
	scoped.Projects = []string{"HUB"}
	rig.Broker.Says(agentToken, scoped)
	apitest.SeedExec(t, rig.Database, "the project that the writing session works for", `insert into session_projects (session_id, project_key) values ($1, 'VAULT')`, writer)
	apitest.SeedExec(t, rig.Database, "the mark that every session's projects are recorded", `insert into session_projects_filled default values on conflict do nothing`)
	if response := apitest.AgentRequest(t, rig.Handler, http.MethodPut, "/api/v2/settings/delivery", map[string]any{
		"deploy_repo": "acme/widgets", "deploy_workflow_path": "deploy.yml", "production_job_names": []string{"release"},
		"pr_checks_workflow_path": ".github/workflows/pr-checks.yml", "population_authors": []string{"octocat"},
		"actor": model.Actor{Kind: "session", ID: writer, Origin: &origin},
	}, testserver.PersonalTokenHolding(t, rig.Database, model.ScopeSettings)); response.Code != http.StatusOK {
		t.Fatalf("change the delivery settings as VAULT's agent: %d %s", response.Code, response.Body)
	}

	read := func(request *http.Request) string {
		t.Helper()
		response := rig.Serve(request)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s = %d %s, want 200", request.URL, response.Code, response.Body)
		}
		return response.Body.String()
	}
	requireHeld := func(what string, words ...string) {
		t.Helper()
		for _, visibility := range []string{"public", "private", "public"} {
			apitest.SeedExec(t, rig.Database, "VAULT made "+visibility, `update projects set owner = 'alice', visibility = $1 where key = 'VAULT'`, visibility)
			for _, target := range []string{"/api/v1/settings/delivery", "/api/v2/settings/delivery"} {
				member := read(apitest.NewDispatchRequest(t, http.MethodGet, target, nil, "alice"))
				for _, word := range words {
					if !strings.Contains(member, word) {
						t.Errorf("%s: GET %s with VAULT %s shows alice no %q of the agent that changed the settings: %s", what, target, visibility, word, member)
					}
				}
				for name, outside := range map[string]string{
					"bob":           read(apitest.NewDispatchRequest(t, http.MethodGet, target, nil, "bob")),
					"alice's agent": read(caller.Presenting(t, http.MethodGet, target, agentToken, nil)),
				} {
					if visibility == "public" {
						if outside != member {
							t.Errorf("%s: GET %s with VAULT public answers %s\n%s\nand alice\n%s", what, target, name, outside, member)
						}
						continue
					}
					if fields := apitest.LeakedFields(outside, append(slices.Clone(words), "VAULT"), apitest.SightCall{}); len(fields) > 0 {
						t.Errorf("%s: GET %s shows %s the origin or project of VAULT's agent in %s", what, target, name, strings.Join(fields, ", "))
					}
					if !strings.Contains(outside, `"deploy_repo":"acme/widgets"`) || !strings.Contains(outside, writer) {
						t.Errorf("%s: GET %s no longer answers %s the settings and who changed them: %s", what, target, name, outside)
					}
				}
			}
		}
	}
	requireHeld("the agent's session works for VAULT", words...)
	apitest.SeedExec(t, rig.Database, "a session that works for no project", `delete from session_projects where session_id = $1`, writer)
	apitest.SeedExec(t, rig.Database, "VAULT's key in the row", `update delivery_settings set updated_by = jsonb_set(updated_by, '{project}', '"VAULT"')`)
	requireHeld("the row names VAULT", append(words, `"project":"VAULT"`)...)
}
