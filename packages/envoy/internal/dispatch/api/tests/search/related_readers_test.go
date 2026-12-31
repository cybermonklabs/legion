//go:build testhooks

package search_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

func TestRelatedItemsAreHeldToTheProjectsThatTheirReaderSees(t *testing.T) {
	t.Parallel()
	f := testserver.SeedProjectAccess(t, true)
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
		Store: f.Database, SlotWait: apitest.PastTheRun, RelatedBound: apitest.MeaningVerdictBound(t),
		Embedder: &apitest.FakeEmbedder{Vectors: map[string][]float32{apitest.ProjectAccessWord: apitest.QueryVector()}},
	})
	(*api.ServerSearchBoundForTest(rig.Served)) = apitest.PastTheRun
	atSignIn := func(login string) func(method, target string, body any) *httptest.ResponseRecorder {
		return func(method, target string, body any) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, rig.Handler, method, target, body, login)
		}
	}
	agentOf := func(person string, projects ...string) func(method, target string, body any) *httptest.ResponseRecorder {
		agent := testserver.NewPersonsAgent(t, rig, person, projects...)
		return func(method, target string, body any) *httptest.ResponseRecorder {
			return rig.Serve(agent.Broker.Presenting(t, method, target, agent.Token, body))
		}
	}
	title := map[string]any{"title": apitest.ProjectAccessWord}
	for _, reader := range []struct {
		name   string
		member bool
		send   func(method, target string, body any) *httptest.ResponseRecorder
	}{
		{"a member at the sign-in", true, atSignIn("alice")},
		{"the project's agent", true, agentOf("alice", "OPEN", "VAULT")},
		{"an outsider at the sign-in", false, atSignIn("bob")},
		{"an outsider's agent", false, agentOf("bob")},
		{"a member's agent with a token for another project", false, agentOf("alice", "OPEN")},
	} {
		for _, form := range []struct {
			method, target string
			body           any
			others         bool
		}{
			{http.MethodGet, "/api/v1/projects/OPEN/related?title=" + apitest.ProjectAccessWord, nil, false},
			{http.MethodPost, "/api/v1/projects/OPEN/related", title, true},
			{http.MethodPost, "/api/v2/projects/OPEN/related-searches?include=other_projects", title, true},
		} {
			answer := reader.send(form.method, form.target, form.body)
			body := answer.Body.String()
			if answer.Code != http.StatusOK || !strings.Contains(body, "OPEN-1") {
				t.Errorf("%s as %s: %d %s, want 200 with an item of OPEN", form.target, reader.name, answer.Code, body)
			}
			if names := strings.Contains(body, "VAULT"); names != (reader.member && form.others) {
				t.Errorf("%s as %s names the private project: %t, want %t: %s", form.target, reader.name, names, !names, body)
			}
			for _, item := range f.Items["VAULT"] {
				if id := item[strings.Index(item, " ")+1:]; !reader.member && strings.Contains(body, id) {
					t.Errorf("%s as %s offers %s of the private project: %s", form.target, reader.name, item, body)
				}
			}
		}
	}
}
