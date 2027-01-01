//go:build testhooks

package asks_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
)

func TestTheTreesOfAPlanAndOfChangedNodesReachOnlyReadersOfTheirProject(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Lifetime: t.Context()})
	for project, word := range map[string]string{apitest.PrivateTestProject: "hidden", apitest.BrokerTestProject: "public"} {
		issue := rig.Issue(t, project, "Work with a plan", nil)
		document := testserver.CreateIssueDocument(t, rig.Handler, issue, "plan.md",
			":::plan_task{#audit}\nCheck the **"+word+"-plan** image.\n:::\n")
		daemon := "plan-words-daemon-" + project
		rig.Broker.Says(daemon, testserver.LiveDaemonTokenOf(rig.Caller.Jkt, project))
		apitest.RequireTaken(t, "record a plan with words in "+project,
			rig.Send(t, daemon, http.MethodPut, "/api/v2/issues/"+issue+"/plans/"+uuid.NewString(), map[string]any{
				"generation": 1, "source": "owner", "actor": apitest.DaemonSessionOf(project), "artifact_id": document.ID, "version": 1,
				"tasks": []any{apitest.CloseTask("audit", nil)},
			}), http.StatusOK)
		posted := rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "Keep the order."})
		apitest.RequireTaken(t, "comment in "+project, posted, http.StatusCreated)
		apitest.RequireTaken(t, "propose a requirement in "+project,
			rig.AsPerson(t, http.MethodPost, "/api/v2/issues/"+issue+"/node-operations", map[string]any{"ops": []map[string]any{{
				"op": "create", "kind": "requirement", "text": "Keep the **" + word + "-node** in its place.",
				"under": "dispatch://" + issue + "/comment/" + apitest.DecodeBody[model.Comment](t, posted).ID,
			}}}), http.StatusOK)
	}
	rig.MakePrivate(t)

	const path = "/api/v2/events?after=0"
	for _, reader := range []struct {
		name, token string
		sees        bool
	}{{"a reader of the private project", apitest.NamingToken, true}, {"a reader of the public project alone", apitest.ScopedToken, false}} {
		body := apitest.AwaitHorizonRead(t, rig.Database, path, func() string {
			request := rig.Caller.Presenting(t, http.MethodGet, path, reader.token, nil)
			request.Header.Set(texttrees.Header, "1")
			response := rig.Serve(request)
			apitest.RequireTaken(t, path, response, http.StatusOK)
			return response.Body.String()
		}, func(body string) bool { return strings.Contains(body, "public-node") }, func(body string) string { return body })
		for _, kind := range []string{"plan", "node"} {
			if !strings.Contains(body, `"text":"public-`+kind+`"`) {
				t.Errorf("%s gets no tree of the public %s's words: %s", reader.name, kind, body)
			}
			if strings.Contains(body, `"text":"hidden-`+kind+`"`) != reader.sees {
				t.Errorf("%s: a tree of the private %s's words is in the answer: %t, want %t", reader.name, kind, !reader.sees, reader.sees)
			}
			if strings.Contains(body, "hidden-"+kind) != reader.sees {
				t.Errorf("%s: the private %s's words are in the answer: %t, want %t", reader.name, kind, !reader.sees, reader.sees)
			}
		}
	}
}
