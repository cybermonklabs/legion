//go:build testhooks

package going_test

import (
	"encoding/json"
	"net/http"
	"slices"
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
	apitest.PlaceSession(t, rig.Database, "ses-private", apitest.PrivateTestProject, "")
	apitest.PlaceSession(t, rig.Database, "ses-public", apitest.BrokerTestProject, "")
	apitest.SeedExec(t, rig.Database, "a claim and an architecture source of the private project", `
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
	type reads func(tool, arguments string) (agentwire.CallAnswer, error)
	started := func(login string) reads {
		t.Helper()
		run := apitest.StartCommandBarRun(t, rig.Handler, login)
		claim, err := client.Claim(t.Context(), agentwire.ClaimRequest{Instance: "run-of-" + login})
		if err != nil || claim.Run == nil || claim.Run.ID != run {
			t.Fatalf("claim %s's run: %+v, %v", login, claim.Run, err)
		}
		return func(tool, arguments string) (agentwire.CallAnswer, error) {
			return client.Call(t.Context(), agentwire.CallRequest{
				Run: run, LeaseToken: claim.Run.LeaseToken, Kind: agentwire.KindRoute, Tool: tool, Arguments: json.RawMessage(arguments),
			})
		}
	}
	ofIssue, ofProject := `{"issue":"`+issue+`"}`, `{"project":"`+apitest.PrivateTestProject+`"}`

	member := started(apitest.ListedPerson)
	for _, reader := range []struct {
		login            string
		read             reads
		private          int
		sessions, claims []string
	}{
		{apitest.ListedPerson, member, http.StatusOK, []string{"ses-private", "ses-public"}, []string{issue}},
		{apitest.UnlistedPerson, started(apitest.UnlistedPerson), http.StatusNotFound, []string{"ses-public"}, nil},
	} {
		for _, read := range []struct {
			tool, arguments, path string
			status                int
		}{
			{"dispatch_whoami", `{}`, "/api/v1/whoami", http.StatusOK},
			{"dispatch_limits", `{}`, "/api/v1/limits", http.StatusOK},
			{"dispatch_priorities", `{}`, "/api/v2/priorities", http.StatusOK},
			{agentwire.ReadProgress, ofIssue, "/api/v2/issues/" + issue, reader.private},
			{agentwire.ReadProgress, ofProject, "/api/v2/projects/" + apitest.PrivateTestProject + "/issues", reader.private},
			{agentwire.ReadArchitecture, ofProject, "/api/v2/projects/" + apitest.PrivateTestProject + "/architecture", reader.private},
		} {
			own := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, read.path, nil, reader.login)
			run, err := reader.read(read.tool, read.arguments)
			if err != nil {
				t.Fatalf("%s's run reads %s %s: %v", reader.login, read.tool, read.arguments, err)
			}
			if own.Code != read.status || run.Status != read.status {
				t.Errorf("%s reads %s: %d alone and %d in a run, want %d", reader.login, read.path, own.Code, run.Status, read.status)
			} else if string(run.Body) != own.Body.String() {
				t.Errorf("%s's run reads %s as\n%s\nand they as\n%s", reader.login, read.path, run.Body, own.Body)
			}
		}

		var told core.GoingRosterForTest
		if answer, err := reader.read(agentwire.ReadRoster, `{}`); err != nil || json.Unmarshal(answer.Body, &told) != nil {
			t.Fatalf("%s's run is told of the agents: %d %s, %v", reader.login, answer.Status, answer.Body, err)
		}
		var own, sessions, claims []string
		for _, agent := range apitest.DecodeBody[[]core.AgentResponseForTest](t, apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v1/agents", nil, reader.login)) {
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
	_, err = member(agentwire.ReadProgress, ofIssue)
	apitest.RequireAgentCode(t, err, agentwire.CodeCallRefused)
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
		reader := *core.ResolvedCallerActorForTest(&caller)
		ctx := core.WithRequestViewerForTest(api.ServerRequestContextForTest(rig.Served, t.Context()), reader)
		answer, err := api.ServerGoingCandidateReadForTest(rig.Served, ctx, asOwner, reader, "dispatch_read", json.RawMessage(`{"issue":"`+issue+`"}`))
		if err != nil || answer.Status != want {
			t.Errorf("a tool of %s's run names the issue: %d %s, %v, want %d", login, answer.Status, answer.Body, err, want)
		}
	}
}

// TestATokenReadsARunOnlyWhereItsListHoldsWhatTheRunRead: a person starts the run at their sign-in, and it reads a
// project that is private afterwards.
func TestATokenReadsARunOnlyWhereItsListHoldsWhatTheRunRead(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	runner := newSourceRunner(t, rig)
	issue := rig.Issue(t, apitest.PrivateTestProject, "The launch", nil)
	run := runner.start(t)
	run.read(t, agentwire.ReadProgress, `{"issue":"`+issue+`"}`)
	run.write(t, "The launch is set.")
	run.end(t)
	rig.MakePrivate(t)
	testserver.SeedMember(t, rig.Database, rig.Deps, "bob@example.com", "full", apitest.PrivateTestProject)
	mint := func(name string, projects ...string) string {
		t.Helper()
		return apitest.MintPersonalToken(t, rig.Handler, "bob@example.com", name, []string{model.ScopePerson}, projects...).Token
	}
	for _, token := range []struct {
		name, token string
		reads       bool
	}{
		{"a token that lists both projects", mint("both projects", apitest.BrokerTestProject, apitest.PrivateTestProject), true},
		{"a token that lists the other project", mint("the other project", apitest.BrokerTestProject), false},
		{"a token without a list", mint("no list"), false},
	} {
		for _, part := range []string{"", "/events", "/plan"} {
			path := func(id string) string { return apitest.CommandBarRuns + "/" + id + part }
			signedIn := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path(run.id), nil, "bob@example.com")
			missing := apitest.AgentRequest(t, rig.Handler, http.MethodGet, path(apitest.MissingResult), nil, token.token)
			got, want := apitest.AgentRequest(t, rig.Handler, http.MethodGet, path(run.id), nil, token.token), missing
			if signedIn.Body.String() == missing.Body.String() {
				t.Fatalf("GET %s answers the run's person at their sign-in like a missing run: %d %s", part, signedIn.Code, signedIn.Body)
			}
			if token.reads {
				want = signedIn
			}
			if got.Code != want.Code || got.Body.String() != want.Body.String() {
				t.Errorf("GET %s answers %s %d %s, want %d %s", path(run.id), token.name, got.Code, got.Body, want.Code, want.Body)
			}
		}
	}
}
