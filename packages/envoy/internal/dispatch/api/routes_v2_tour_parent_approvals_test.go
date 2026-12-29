package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
)

func parentApprovalCreateRequest(t *testing.T, handler http.Handler, parent string, brokerSays func(string, ciphertoken.Introspection)) (tourRequest, string) {
	t.Helper()
	project := legionProjectOf(parent)
	child := asOfIssue(t, handler, map[string]any{
		"project": project, "parent": parent, "title": "Describe the child's context",
		"spec": "# Context\n\nNo requirement here.\n",
	})
	caller := newBrokerCaller(t)
	architect := personScopedTokenAnswer(caller.jkt)
	architectToken := "a-parent-approval-architect-token-" + child.Key
	brokerSays(architectToken, architect)
	daemonToken := "a-parent-approval-daemon-token-" + child.Key
	brokerSays(daemonToken, liveDaemonTokenOf(caller.jkt, project))

	published := httptest.NewRecorder()
	handler.ServeHTTP(published, caller.presenting(t, http.MethodPut, "/api/v2/issues/"+parent+"/role-holder-session-set", daemonToken,
		map[string]any{"holders": parentApprovalArchitectHolder(parent, architect.Session)}))
	requireTaken(t, "publish the parent architect of "+parent, published, http.StatusOK)

	return tourRequest{
		Path: map[string]string{"key": child.Key},
		Body: map[string]any{"spec_version": 1},
		As:   tourCaller{Token: architectToken, Broker: caller},
	}, child.PrimaryArtifactID
}
