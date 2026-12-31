//go:build testhooks

package delivery_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// TestAnOutsiderFindsNoWordOfAPrivateProjectOnTheQuietDeliveryRoutes: a deploy, a label write and the
// decisions of the merge window belong to a pull request of VAULT's, those that a push and those that
// a change of its issue in Dispatch caused; it stands past the cap of the merge queue, a CI reconcile
// pass stopped at it, and the delivery settings' last error names its issue. Once VAULT is private,
// alice, whom its list names, is answered on each route what she was answered before, byte for byte
// but for the time of the read, and bob, whom it does not name, is answered no word of VAULT's: not
// its key, nor the title of the issue or of the pull request. He still learns that there is an error.
// The number and the commit may stay. An agent of alice's whose token from the broker names HUB alone
// is answered bob's bytes. While VAULT is public all are answered the same bytes. Alice is shown
// VAULT's key in the last error alone: on the other routes the test guards against a later field that
// holds one. VAULT's exclusion roster answers the broker service configured for it with its members.
// It refuses alice as no service, and to bob and to alice's agent VAULT is a project that does not
// exist.
func TestAnOutsiderFindsNoWordOfAPrivateProjectOnTheQuietDeliveryRoutes(t *testing.T) {
	t.Parallel()
	const (
		repo, day = "acme/widgets", "2026-12-07"
		service   = "roster-reader"
	)
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
		ExclusionRosterReaders: map[string]string{"VAULT": service},
		DeliveryTestOptions:    apitest.DeliveryTestOptions{MergeWindowRepos: []string{repo}, MergeWindowQueueCaps: mergewindow.QueueCaps{repo: 1}},
	})
	apitest.SeedHubSettings(t, rig.Database)
	apitest.SeedPeople(t, rig.Database, "alice", "bob")
	apitest.CreateTestProject(t, rig.Handler, "HUB", "VAULT")
	apitest.SeedExec(t, rig.Database, "VAULT's guest", `insert into project_access (project_key, principal_kind, principal, added_by)
		values ('VAULT', 'person', 'guest@example.org', '{"kind":"user","id":"alice"}')`)
	apitest.SeedExec(t, rig.Database, "the repository the merge window serves", `insert into merge_window_repositories
		(repo, default_branch, base_sha, required_checks, read_at) values ($1, 'main', 'base', $2, now())`, repo, []string{checknames.MergeWindowCheck})
	for _, pull := range []struct {
		number                int
		project, issue, title string
	}{{vaultRankedPull, "VAULT", "Quokka ledger", "narwhal export"}, {hubRankedPull, "HUB", "Plum harvest", "plum jam"}} {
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
	apitest.SeedExec(t, rig.Database, "the journal's pass over what changed in Dispatch", `select merge_window_journal_dispatch_changes()`)
	apitest.SeedExec(t, rig.Database, "the day of those changes", `update merge_window_events set event_at = '2026-12-07T11:00:00Z' where source = 'dispatch'`)
	pass := apitest.EndedCIPass(t, rig.Database, uuid.NewString(), time.Minute, "complete")
	apitest.SeedExec(t, rig.Database, "the pull request the pass stopped at", `update ci_reconcile_passes set cursor_from = $1, cursor_number = $1 where id = $2`, vaultRankedPull, pass)

	apitest.SeedExec(t, rig.Database, "the last error of the deliveries", `update delivery_settings set last_error = $1`,
		fmt.Sprintf("record issue.deployed for %s#%d on VAULT-1: no such session", repo, vaultRankedPull))

	vaultCommit, hubCommit := fmt.Sprintf("%040d", vaultRankedPull), fmt.Sprintf("%040d", hubRankedPull)
	apitest.SeedExec(t, rig.Database, "a merge queue past its cap", `insert into merge_window_queues (repo, read_at, entries) values ($1, now(), $2)`, repo,
		fmt.Sprintf(`[{"number": %d, "head": %q, "group": "group-1", "position": 1, "state": "AWAITING_CHECKS"}, {"number": %d, "head": %q, "position": 2, "state": "QUEUED"}]`,
			hubRankedPull, hubCommit, vaultRankedPull, vaultCommit))
	passRow := fmt.Sprintf(`"id":%d,`, pass)
	routes := map[string][]string{
		"/api/v1/deploys?repo=" + repo:                                {vaultCommit, hubCommit},
		"/api/v2/deploys?repo=" + repo:                                {vaultCommit, hubCommit},
		"/api/v2/merge-window/decisions?repo=" + repo + "&day=" + day: {`"kind":"push"`, `"kind":"rank"`, `"kind":"issue_link"`, `"kind":"design_gate"`, vaultCommit, hubCommit},
		"/api/v2/merge-window/labels?repo=" + repo + "&day=" + day:    {vaultCommit, hubCommit},
		"/api/v1/merge-window/repos/" + repo + "/tail":                {`"remove":[{"place":2,`, vaultCommit, hubCommit},
		"/api/v1/ci-reconcile/passes":                                 {passRow},
		"/api/v2/ci-reconcile-passes":                                 {passRow},
		"/api/v1/settings/delivery":                                   {"on VAULT-1: no such session", `"last_error":"`},
		"/api/v2/settings/delivery":                                   {"on VAULT-1: no such session", `"last_error":"`},
	}
	markers := []string{"VAULT", "Quokka", "narwhal", "guest@example.org", "no such session"}
	const agentToken, serviceToken = "a-token-of-alices-agent", "a-token-of-the-roster-reader"
	caller := testserver.NewBrokerCaller(t)
	scoped := apitest.PersonScopedTokenAnswer(caller.Jkt)
	scoped.Projects = []string{"HUB"}
	rig.Broker.Says(agentToken, scoped)
	alice, bob := outsiderPerson(t, "alice"), outsiderPerson(t, "bob")
	agent := func(target string) *http.Request {
		t.Helper()
		return caller.Presenting(t, http.MethodGet, target, agentToken, nil)
	}
	read := func(request func(target string) *http.Request) map[string]string {
		t.Helper()
		answers := map[string]string{}
		for target := range routes {
			answers[target] = withoutClock([]byte(outsiderAnswer(t, rig.Handler, request(target))))
		}
		return answers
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
	requireSameAnswers(t, "bob before VAULT is private", read(bob), before)
	requireSameAnswers(t, "alice's agent before VAULT is private", read(agent), before)

	makeVault("private")
	requireSameAnswers(t, "alice once VAULT is private", read(alice), before)
	outside := read(bob)
	requireSameAnswers(t, "alice's agent once VAULT is private", read(agent), outside)
	for target, body := range outside {
		if fields := apitest.LeakedFields(body, markers, apitest.SightCall{}); len(fields) > 0 {
			t.Errorf("GET %s shows bob %q of VAULT's in %s", target, apitest.HeldMarkers(markers, apitest.SightCall{}, body), strings.Join(fields, ", "))
		}
		if row := routes[target][len(routes[target])-1]; !strings.Contains(body, row) {
			t.Errorf("GET %s no longer answers bob the row with %s: %s", target, row, body)
		}
		if strings.Contains(body, `"last_error":""`) {
			t.Errorf("GET %s answers bob an error without a word: %s", target, body)
		}
	}

	const roster = "/api/v2/projects/VAULT/exclusion-roster"
	answer := apitest.ReadOnlyToken(caller.Jkt)
	answer.Service, answer.Session = service, service
	rig.Broker.Says(serviceToken, answer)
	if response := rig.Serve(caller.Presenting(t, http.MethodGet, roster, serviceToken, nil)); response.Code != http.StatusOK ||
		!strings.Contains(response.Body.String(), "guest@example.org") {
		t.Fatalf("GET %s as the service configured for VAULT = %d %s, want 200 with VAULT's guest", roster, response.Code, response.Body)
	}
	refused := func(request func(string) *http.Request, target string) string {
		t.Helper()
		response := rig.Serve(request(target))
		code, message := testserver.RefusalOf(t, response)
		if strings.Contains(response.Body.String(), "guest@example.org") {
			t.Errorf("GET %s names VAULT's guest: %s", target, response.Body)
		}
		return fmt.Sprintf("%d %s %s", response.Code, code, strings.ReplaceAll(message, "VAULT", "NONE"))
	}
	if got, want := refused(alice, roster), fmt.Sprintf("%d %s ", http.StatusForbidden, apicode.ServiceCallerRequired.Name()); !strings.HasPrefix(got, want) {
		t.Errorf("GET %s as alice = %s, want %s", roster, got, want)
	}
	for who, request := range map[string]func(string) *http.Request{"bob": bob, "alice's agent": agent} {
		got, want := refused(request, roster), refused(request, "/api/v2/projects/NONE/exclusion-roster")
		if got != want || !strings.HasPrefix(want, "404 ") {
			t.Errorf("GET %s as %s = %s, want a 404 as for a project that does not exist, which is %s", roster, who, got, want)
		}
	}

	makeVault("public")
	requireSameAnswers(t, "bob once VAULT is public again", read(bob), before)
}
