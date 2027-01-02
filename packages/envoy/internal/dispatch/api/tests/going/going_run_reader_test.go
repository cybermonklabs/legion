//go:build testhooks

package going_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestARunFromTheCommandBarReadsWhatItsPersonSees(t *testing.T) {
	t.Parallel()
	roster := &apitest.FakeRoster{}
	roster.Set("ses-private")
	roster.Set("ses-public")
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{EnvoyURL: testserver.RosterListenerURL(t, roster)})
	issue := rig.Issue(t, apitest.PrivateTestProject, "An issue of a private project", nil)
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.ListedPerson, "full", apitest.PrivateTestProject)
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
	apitest.SeedExec(t, rig.Database, "a session in each project, and a claim and an architecture source of the private one", `
		insert into session_projects_filled default values on conflict do nothing;
		insert into session_projects (session_id, project_key) values
			('ses-private', '`+apitest.PrivateTestProject+`'), ('ses-public', '`+apitest.BrokerTestProject+`');
		update issues set claimed_by = '{"kind":"session","id":"ses-private"}', claimed_at = now()
			where project_key = '`+apitest.PrivateTestProject+`';
		insert into architecture_sources (project_key, repo, branch, installation_id, created_by)
			values ('`+apitest.PrivateTestProject+`', 'acme/arch', 'main', 1, '{"kind":"system","id":"test"}')`)
	rig.MakePrivate(t)
	listener, err := api.ServerListenAgentAtItsDirectoryForTest(rig.Served, "")
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	client := agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}
	started := func(login string) func(tool, arguments string) agentwire.CallAnswer {
		t.Helper()
		run := apitest.StartCommandBarRun(t, rig.Handler, login)
		claim, err := client.Claim(t.Context(), agentwire.ClaimRequest{Instance: "run-of-" + login})
		if err != nil || claim.Run == nil || claim.Run.ID != run {
			t.Fatalf("claim %s's run: %+v, %v", login, claim.Run, err)
		}
		return func(tool, arguments string) agentwire.CallAnswer {
			t.Helper()
			answer, err := client.Call(t.Context(), agentwire.CallRequest{
				Run: run, LeaseToken: claim.Run.LeaseToken, Kind: agentwire.KindRoute, Tool: tool, Arguments: json.RawMessage(arguments),
			})
			if err != nil {
				t.Fatalf("%s's run reads %s %s: %v", login, tool, arguments, err)
			}
			return answer
		}
	}
	ofIssue := `{"method":"GET","path":"/api/v2/issues/` + issue + `"}`
	ofProject := func(read string) string {
		return `{"method":"GET","path":"/api/v2/projects/` + apitest.PrivateTestProject + `/` + read + `"}`
	}

	member := started(apitest.ListedPerson)
	for _, reader := range []struct {
		login    string
		read     func(tool, arguments string) agentwire.CallAnswer
		private  int
		sessions []string
	}{
		{apitest.ListedPerson, member, http.StatusOK, []string{"ses-private", "ses-public"}},
		{apitest.UnlistedPerson, started(apitest.UnlistedPerson), http.StatusNotFound, []string{"ses-public"}},
	} {
		for _, read := range []struct {
			tool, arguments, path string
			status                int
		}{
			{agentwire.ToolDispatch, `{"method":"GET","path":"/api/v2/me"}`, "/api/v2/me", http.StatusOK},
			{agentwire.ToolDispatch, `{"method":"GET","path":"/api/v2/limit-set"}`, "/api/v2/limit-set", http.StatusOK},
			{agentwire.ToolDispatch, `{"method":"GET","path":"/api/v2/priorities"}`, "/api/v2/priorities", http.StatusOK},
			{agentwire.ToolDispatch, `{"method":"GET","path":"/api/v2/agents"}`, "/api/v2/agents", http.StatusOK},
			{agentwire.ToolDispatch, ofIssue, "/api/v2/issues/" + issue, reader.private},
			{agentwire.ToolDispatch, ofProject("issues"), "/api/v2/projects/" + apitest.PrivateTestProject + "/issues", reader.private},
			{agentwire.ToolDispatch, ofProject("architecture"), "/api/v2/projects/" + apitest.PrivateTestProject + "/architecture", reader.private},
		} {
			own := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, read.path, nil, reader.login)
			run := reader.read(read.tool, read.arguments)
			if own.Code != read.status || run.Status != read.status {
				t.Errorf("%s reads %s: %d alone and %d in a run, want %d", reader.login, read.path, own.Code, run.Status, read.status)
			} else if string(run.Body) != own.Body.String() {
				t.Errorf("%s's run reads %s as\n%s\nand they as\n%s", reader.login, read.path, run.Body, own.Body)
			}
		}

		var own []string
		for _, agent := range apitest.DecodeBody[core.PageForTest[core.AgentResponseForTest]](t, apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/agents", nil, reader.login)).Items {
			own = append(own, agent.SessionID)
		}
		if !slices.Equal(own, reader.sessions) {
			t.Errorf("%s sees the agents %v, want %v", reader.login, own, reader.sessions)
		}
	}

	apitest.AccessWrite(t, rig.Database, "take "+apitest.ListedPerson+" off the project", func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(t.Context(), tx, rig.Deps.Events, apitest.PrivateTestProject, access.PrincipalPerson, apitest.ListedPerson,
			model.Actor{Kind: "user", ID: apitest.BrokerTestPerson})
		return err
	})
	if read := member(agentwire.ToolDispatch, ofIssue); read.Status != http.StatusNotFound {
		t.Errorf("a run whose person lost the project reads its issue: %d %s", read.Status, read.Body)
	}
}

func TestTheDispatchToolOfARunReadsOnlyAnIssueItsPersonSees(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	issue := rig.Issue(t, apitest.PrivateTestProject, "An issue of a private project", nil)
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.ListedPerson, "full", apitest.PrivateTestProject)
	rig.MakePrivate(t)
	for login, want := range map[string]int{apitest.ListedPerson: http.StatusOK, apitest.UnlistedPerson: http.StatusNotFound} {
		run := apitest.StartCommandBarRun(t, rig.Handler, login)
		caller, err := api.ServerGoingGrantCallerOnForTest(rig.Served, t.Context(), rig.Database.Pool, run, time.Now().Add(time.Hour), false)
		if err != nil {
			t.Fatalf("resolve the caller of %s's run: %v", login, err)
		}
		answer := api.ServerServeAgentReadForTest(rig.Served, t.Context(), caller, "/api/v2/issues/"+issue)
		if answer.Status != want {
			t.Errorf("the dispatch tool of %s's run reads the issue: %d %s, want %d", login, answer.Status, answer.Body, want)
		}
	}
}

func TestTheDispatchToolOfARunReadsAHiddenSessionAsOneThatDispatchDoesNotKnow(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	rig.Issue(t, apitest.PrivateTestProject, "An issue of a private project", nil)
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.ListedPerson, "full", apitest.PrivateTestProject)
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
	apitest.SeedExec(t, rig.Database, "place a session in each project", `insert into session_projects (session_id, project_key) values ('ses-hidden', $1), ('ses-public', $2)`,
		apitest.PrivateTestProject, apitest.BrokerTestProject)
	apitest.SeedExec(t, rig.Database, "mark the session pairs filled", `insert into session_projects_filled default values on conflict do nothing`)
	rig.MakePrivate(t)
	const hidden, unknown, public = "/api/v2/agents/ses-hidden/artifacts", "/api/v2/agents/ses-unknown/artifacts", "/api/v2/agents/ses-public/artifacts"
	read := func(login, path string) agentwire.CallAnswer {
		t.Helper()
		run := apitest.StartCommandBarRun(t, rig.Handler, login)
		caller, err := api.ServerGoingGrantCallerOnForTest(rig.Served, t.Context(), rig.Database.Pool, run, time.Now().Add(time.Hour), false)
		if err != nil {
			t.Fatalf("resolve the caller of %s's run: %v", login, err)
		}
		return api.ServerServeAgentReadForTest(rig.Served, t.Context(), caller, path)
	}
	if listed := read(apitest.ListedPerson, hidden); listed.Status != http.StatusOK {
		t.Errorf("control: the run of %s, who sees the session's project, reads it: %d %s, want 200", apitest.ListedPerson, listed.Status, listed.Body)
	}
	if seen := read(apitest.UnlistedPerson, public); seen.Status != http.StatusOK {
		t.Errorf("control: the run of %s reads a session of a public project: %d %s, want 200", apitest.UnlistedPerson, seen.Status, seen.Body)
	}
	directHidden := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, hidden, nil, apitest.UnlistedPerson)
	directUnknown := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, unknown, nil, apitest.UnlistedPerson)
	if directHidden.Code != http.StatusOK || directHidden.Code != directUnknown.Code || directHidden.Body.String() != directUnknown.Body.String() {
		t.Fatalf("control: %s's own reads answer %d %s for the hidden session and %d %s for the unknown one, want the route's one answer for both",
			apitest.UnlistedPerson, directHidden.Code, directHidden.Body, directUnknown.Code, directUnknown.Body)
	}
	ofHidden, ofUnknown := read(apitest.UnlistedPerson, hidden), read(apitest.UnlistedPerson, unknown)
	if ofHidden.Status != http.StatusNotFound {
		t.Errorf("control: the run of %s reads a session of a project it may not see: %d %s, want it withheld", apitest.UnlistedPerson, ofHidden.Status, ofHidden.Body)
	}
	if ofHidden.Status != ofUnknown.Status || !bytes.Equal(ofHidden.Body, ofUnknown.Body) || ofHidden.ContentType != ofUnknown.ContentType || ofHidden.ETag != ofUnknown.ETag {
		t.Errorf("the run of %s tells a session of a project it may not see, %d %s, from one that Dispatch does not know, %d %s",
			apitest.UnlistedPerson, ofHidden.Status, ofHidden.Body, ofUnknown.Status, ofUnknown.Body)
	}
}

// TestTheFirstLineOfAPageWithAHiddenSessionIsTheSameOnBothPools reads the first line of the command bar on a page of a
// public issue that also names an agent session of a private project, as a person who may not see that project. The
// place is lost, so the decision model is not told the page's issue (this_issue). The line answers the same on a server
// that reads as the tables' owner and with every statement in the role of requests and row security on. A page whose
// session is public tells the model its issue on both.
func TestTheFirstLineOfAPageWithAHiddenSessionIsTheSameOnBothPools(t *testing.T) {
	t.Parallel()
	roster := &apitest.FakeRoster{}
	roster.Set("ses-hidden")
	roster.Set("ses-public")
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{EnvoyURL: testserver.RosterListenerURL(t, roster)})
	issue := rig.Issue(t, apitest.BrokerTestProject, "An issue of the public project", nil)
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
	apitest.SeedExec(t, rig.Database, "place a session in each project", `insert into session_projects_filled default values on conflict do nothing;
		insert into session_projects (session_id, project_key) values ('ses-hidden', '`+apitest.PrivateTestProject+`'), ('ses-public', '`+apitest.BrokerTestProject+`')`)
	rig.MakePrivate(t)
	var mu sync.Mutex
	var told []string
	testserver.ScriptDecisions(t, rig.Served, &apitest.ScriptedDecisions{Seen: func(body []byte) {
		mu.Lock()
		defer mu.Unlock()
		told = append(told, string(body))
	}})
	storetest.TurnRowSecurityOn(t, rig.Database)
	requests := testserver.RoutesOnRequests(t, rig.Database, rig.Served, "POST "+commandBarLines)
	tellsTheIssue := func(handler http.Handler, session string) bool {
		t.Helper()
		mu.Lock()
		told = nil
		mu.Unlock()
		res := apitest.DispatchRequest(t, handler, http.MethodPost, commandBarLines,
			map[string]any{"words": "close it", "context": map[string]string{"issue": issue, "session": session}}, apitest.UnlistedPerson)
		apitest.RequireTaken(t, "read the first line", res, http.StatusOK)
		mu.Lock()
		defer mu.Unlock()
		if len(told) == 0 {
			t.Fatalf("the first line on a page with %s asked the decision model nothing", session)
		}
		return slices.ContainsFunc(told, func(body string) bool { return strings.Contains(body, `"this_issue"`) })
	}
	for _, pool := range []struct {
		name    string
		handler http.Handler
	}{{"the tables' owner", rig.Handler}, {"the role of requests", requests}} {
		if !tellsTheIssue(pool.handler, "ses-public") {
			t.Fatalf("control: as %s, a page whose session is public does not tell the model its issue", pool.name)
		}
	}
	owner := tellsTheIssue(rig.Handler, "ses-hidden")
	if owner {
		t.Fatal("control: as the tables' owner, a page whose session the person may not see tells the model its issue")
	}
	if request := tellsTheIssue(requests, "ses-hidden"); request != owner {
		t.Errorf("in the role of requests a page whose session the person may not see tells the model its issue: %t, as the tables' owner: %t", request, owner)
	}
}
