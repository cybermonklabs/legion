//go:build testhooks

package going_test

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func heldByAnAgentOfThePrivateProject(t *testing.T, rig *testserver.PrivateProjectRig) string {
	t.Helper()
	issue := rig.Issue(t, apitest.BrokerTestProject, "The heron count", nil)
	apitest.RequireTaken(t, "claim the issue as an agent of the private project", rig.Send(t, apitest.NamingToken, http.MethodPost, "/api/v1/issues/"+issue+"/claim",
		map[string]any{"actor": map[string]any{"kind": "session", "id": apitest.BrokerTestSession}}), http.StatusOK)
	return issue
}

func claimedByAHiddenAgent(t *testing.T, rig *testserver.PrivateProjectRig) string {
	t.Helper()
	issue := heldByAnAgentOfThePrivateProject(t, rig)
	rig.Issue(t, apitest.PrivateTestProject, "A child of the heron count", map[string]any{"parent": issue})
	return issue
}

// TestAnIssueHitNamesOnlyWhatItsReaderSees: a visible issue is claimed by an agent of a private project and has one open
// child there. The text for the model names that agent and counts that child only for a reader who sees the project. It
// tells every other reader that the issue is claimed, since a model that reads "nobody" offers it as free to take.
func TestAnIssueHitNamesOnlyWhatItsReaderSees(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	issue := claimedByAHiddenAgent(t, rig)
	const full, limited = "bob@example.com", "carol@example.com"
	testserver.SeedMember(t, rig.Database, rig.Deps, full, "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, limited, "restricted", apitest.BrokerTestProject)
	hit := going.Hit{Kind: "issue", ID: issue, Href: "/issues/" + issue, Snippet: "The heron count"}
	requireFields := func(when, login, want string) {
		t.Helper()
		ctx := rig.Served.RequestContext(core.WithRequestViewer(t.Context(), model.BrowserActor(login)))
		viewer, err := rig.Served.RequestViewer(ctx)
		if err != nil {
			t.Fatal(err)
		}
		texts, _, err := api.GoingItemTextForTest(ctx, rig.Served.Deps.Store.Pool, viewer, []going.Hit{hit}, contracts.GoingHitRuneMax)
		if err != nil {
			t.Fatal(err)
		}
		if fields := texts[hit.Key()].Fields; !strings.Contains(fields, want) {
			t.Errorf("%s, the model reads %q for %s, want %q in it", when, fields, login, want)
		}
	}
	const named, unnamed = "; open children: 1; claimed by: session " + apitest.BrokerTestSession + ";", "; open children: 0; claimed by: system " + contracts.DispatchHiddenWorkflowActorID + ";"
	requireFields("while every project is public", full, named)
	rig.MakePrivate(t)
	requireFields("once the agent's project is private", apitest.BrokerTestPerson, named)
	requireFields("once the agent's project is private", full, unnamed)
	requireFields("once the agent's project is private", limited, unnamed)
}

// TestARunKeepsTheProjectOfAnAgentThatItNames: a card and a run of the command bar read an issue that an agent of a
// private project claims. For a member of that project both name the agent, and both are gone once the member loses the
// project. For an outsider neither names it, and both stay readable.
func TestARunKeepsTheProjectOfAnAgentThatItNames(t *testing.T) {
	t.Parallel()
	const reader, words = "bob@example.com", "The herons are counted."
	for name, member := range map[string]bool{"a member who loses the project": true, "an outsider": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			answerer := &fakeAnswerer{searches: "heron", frames: []going.Event{going.Text(words), going.End(4, 0)}}
			rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Answerer: answerer})
			routes := testserver.GoingRoutesRig{Handler: rig.Handler, Server: testserver.DirectServer(rig.Deps), Database: rig.Database}
			runner := newSourceRunner(t, rig)
			issue := claimedByAHiddenAgent(t, rig)
			private := func() {
				rig.MakePrivate(t)
				if member {
					testserver.SeedMember(t, rig.Database, rig.Deps, reader, "full", apitest.PrivateTestProject)
				}
			}
			// A run of the command bar reads no private project, so it can name the agent only before the agent's project is one.
			if !member {
				private()
			}
			run := runner.start(t)
			if body := run.read(t, agentwire.ReadProgress, `{"issue":"`+issue+`"}`); strings.Contains(body, apitest.BrokerTestSession) != member {
				t.Fatalf("the run's model reads %s, want the agent named in it: %t", body, member)
			}
			run.write(t, words)
			run.end(t)
			if projects := run.copied(t); slices.Contains(projects, apitest.PrivateTestProject) != member {
				t.Errorf("the run keeps the projects %v, want the agent's among them: %t", projects, member)
			}
			if member {
				private()
			}

			asked := routes.Ask(t, reader, map[string]any{"words": "How many herons are there?", "project": apitest.BrokerTestProject})
			apitest.RequireTaken(t, "ask the card", asked, http.StatusCreated)
			card := apitest.DecodeBody[apitest.AskedRun](t, asked).ID
			routes.AwaitTerminal(t, card)
			_, _, bodies := answerer.Read()
			if fields := bodies[going.Hit{Kind: "issue", ID: issue}.Key()].Fields; strings.Contains(fields, apitest.BrokerTestSession) != member {
				t.Fatalf("the card's model reads %q, want the agent named in it: %t", fields, member)
			}

			address := "/references?from=" + url.QueryEscape("dispatch://interaction/"+card)
			requireRuns := func(when string, readable bool) {
				t.Helper()
				for _, path := range []string{"/api/v2/going-requests/" + card + "/stream", "/api/v1" + address, "/api/v2" + address, apitest.CommandBarRuns + "/" + run.id} {
					response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, reader)
					shown := strings.Contains(response.Body.String(), words)
					if path == apitest.CommandBarRuns+"/"+run.id {
						shown = response.Code == http.StatusOK
					}
					if shown != readable {
						t.Errorf("%s, GET %s answers %d %s, want the run readable: %t", when, path, response.Code, response.Body, readable)
					}
				}
			}
			requireRuns("after both runs", true)
			if member {
				apitest.SeedExec(t, rig.Database, "take the project from the member", `delete from project_access where project_key = $1 and principal = $2`, apitest.PrivateTestProject, reader)
				requireRuns("once the member lost the project", false)
			}
		})
	}
}
