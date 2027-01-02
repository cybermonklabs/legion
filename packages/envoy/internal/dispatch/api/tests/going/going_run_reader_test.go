//go:build testhooks

package going_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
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
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
	if err := pgx.BeginFunc(t.Context(), rig.Database.Pool, func(tx pgx.Tx) error {
		_, err := graphstore.AddLensKind(t.Context(), tx, graphstore.LensKind{
			ID: "long-kind", Words: strings.Repeat("w", agentwire.CallBodyLimit), Source: "a source", Reference: "its reference",
		}, time.Now().UTC())
		return err
	}); err != nil {
		t.Fatalf("add a lens kind that makes the schema longer than a call's answer: %v", err)
	}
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
	ofIssue, ofProject := `{"issue":"`+issue+`"}`, `{"project":"`+apitest.PrivateTestProject+`"}`

	member := started(apitest.ListedPerson)
	for _, reader := range []struct {
		login            string
		read             func(tool, arguments string) agentwire.CallAnswer
		private          int
		sessions, claims []string
	}{
		{apitest.ListedPerson, member, http.StatusOK, []string{"ses-private", "ses-public"}, []string{issue}},
		{apitest.UnlistedPerson, started(apitest.UnlistedPerson), http.StatusNotFound, []string{"ses-public"}, nil},
	} {
		limits := reader.read("dispatch_limits", `{}`)
		schema := apitest.DecodeBody[struct{ Limits json.RawMessage }](t,
			apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/schema", nil, reader.login))
		if limits.Status != http.StatusOK || limits.Cut || string(limits.Body) != string(schema.Limits) || len(schema.Limits) == 0 {
			t.Errorf("%s's run reads the limits as %d\n%s\nwant 200 and the limits of /api/v2/schema alone\n%s", reader.login, limits.Status, limits.Body, schema.Limits)
		}

		for _, read := range []struct {
			tool, arguments, path string
			status                int
		}{
			{"dispatch_whoami", `{}`, "/api/v2/me", http.StatusOK},
			{"dispatch_priorities", `{}`, "/api/v2/priorities", http.StatusOK},
			{agentwire.ReadProgress, ofIssue, "/api/v2/issues/" + issue, reader.private},
			{agentwire.ReadProgress, ofProject, "/api/v2/projects/" + apitest.PrivateTestProject + "/issues", reader.private},
			{agentwire.ReadArchitecture, ofProject, "/api/v2/projects/" + apitest.PrivateTestProject + "/architecture", reader.private},
		} {
			own := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, read.path, nil, reader.login)
			run := reader.read(read.tool, read.arguments)
			if own.Code != read.status || run.Status != read.status {
				t.Errorf("%s reads %s: %d alone and %d in a run, want %d", reader.login, read.path, own.Code, run.Status, read.status)
			} else if string(run.Body) != own.Body.String() {
				t.Errorf("%s's run reads %s as\n%s\nand they as\n%s", reader.login, read.path, run.Body, own.Body)
			}
		}

		var told going.GoingRosterForTest
		if answer := reader.read(agentwire.ReadRoster, `{}`); json.Unmarshal(answer.Body, &told) != nil {
			t.Fatalf("%s's run is told of the agents: %d %s", reader.login, answer.Status, answer.Body)
		}
		var own, sessions, claims []string
		for _, agent := range apitest.DecodeBody[core.PageForTest[core.AgentResponseForTest]](t, apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/agents", nil, reader.login)).Items {
			own = append(own, agent.SessionID)
		}
		for _, agent := range told.Sessions {
			sessions = append(sessions, agent.SessionID)
			for _, claim := range agent.Claims {
				claims = append(claims, claim.Issue)
			}
		}
		if !slices.Equal(own, reader.sessions) || !slices.Equal(sessions, reader.sessions) || !slices.Equal(claims, reader.claims) {
			t.Errorf("%s sees the agents %v, and their run is told of %v with the claims %v, want %v with %v",
				reader.login, own, sessions, claims, reader.sessions, reader.claims)
		}
	}

	apitest.AccessWrite(t, rig.Database, "take "+apitest.ListedPerson+" off the project", func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(t.Context(), tx, rig.Deps.Events, apitest.PrivateTestProject, access.PrincipalPerson, apitest.ListedPerson,
			model.Actor{Kind: "user", ID: apitest.BrokerTestPerson})
		return err
	})
	if read := member(agentwire.ReadProgress, ofIssue); read.Status != http.StatusNotFound {
		t.Errorf("a run whose person lost the project reads its issue: %d %s", read.Status, read.Body)
	}
}

func TestARunCallsNoHolderEndedWhileNoAbsenceIsKnown(t *testing.T) {
	t.Parallel()
	sessions := &apitest.NativeSessions{}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		EnvoyURL: testserver.RosterListenerURL(t, &apitest.FakeRoster{}), EnvoyDirectory: testserver.NativeDirectory(sessions),
	})
	issue := testserver.CreateTestIssue(t, handler, "HELD", "An issue that a native session holds")
	apitest.SeedExec(t, database, "a claim of the issue", `
		update issues set claimed_by = '{"kind":"session","id":"ses-native"}', claimed_at = now() where key = $1`, issue)
	listener, err := api.ServerListenAgentAtItsDirectoryForTest(served, "")
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	client := agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}
	run := apitest.StartCommandBarRun(t, handler, "alice")
	claim, err := client.Claim(t.Context(), agentwire.ClaimRequest{Instance: "absence"})
	if err != nil || claim.Run == nil {
		t.Fatalf("claim the run: %+v, %v", claim, err)
	}
	requireHolder := func(readService, state string, absenceUnknown bool) {
		t.Helper()
		testserver.ExpireStoredRoster(t, served)
		answer, err := client.Call(t.Context(), agentwire.CallRequest{
			Run: run, LeaseToken: claim.Run.LeaseToken, Kind: agentwire.KindRoute, Tool: agentwire.ReadRoster, Arguments: json.RawMessage(`{}`),
		})
		var told going.GoingRosterForTest
		if err != nil || json.Unmarshal(answer.Body, &told) != nil || len(told.Sessions) != 1 ||
			told.Sessions[0].State != state || told.AbsenceUnknown != absenceUnknown {
			t.Errorf("with the read service %s the run is told %d %s, %v, want the holder %s and absence_unknown %t",
				readService, answer.Status, answer.Body, err, state, absenceUnknown)
		}
	}
	sessions.Stand(apitest.ReadServiceAway(), nil)
	requireHolder("away", "unknown", true)
	sessions.Stand(apitest.ReadServiceBack(), nil)
	requireHolder("back", "gone", false)
}

func TestAToolOfARunNamesOnlyAnIssueItsPersonSees(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	issue := rig.Issue(t, apitest.PrivateTestProject, "An issue of a private project", nil)
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.ListedPerson, "full", apitest.PrivateTestProject)
	rig.MakePrivate(t)
	asOwner := candidateTestDoer(func(r *http.Request) (*http.Response, error) {
		return apitest.DispatchRequest(t, rig.Handler, r.Method, r.URL.RequestURI(), nil, apitest.BrokerTestPerson).Result(), nil
	})
	for login, want := range map[string]int{apitest.ListedPerson: http.StatusOK, apitest.UnlistedPerson: http.StatusNotFound} {
		run := apitest.StartCommandBarRun(t, rig.Handler, login)
		caller, err := api.ServerGoingGrantCallerOnForTest(rig.Served, t.Context(), rig.Database.Pool, run, time.Now().Add(time.Hour), false)
		if err != nil {
			t.Fatalf("resolve the caller of %s's run: %v", login, err)
		}
		answer, err := api.ServerGoingCandidateReadForTest(rig.Served, t.Context(), asOwner, *core.ResolvedCallerActorForTest(&caller), "dispatch_read", json.RawMessage(`{"issue":"`+issue+`"}`))
		if err != nil || answer.Status != want {
			t.Errorf("a tool of %s's run names the issue: %d %s, %v, want %d", login, answer.Status, answer.Body, err, want)
		}
	}
}
