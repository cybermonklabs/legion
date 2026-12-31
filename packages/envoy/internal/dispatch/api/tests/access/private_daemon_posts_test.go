//go:build testhooks

package access_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// A private project's own daemon writes by its token's list, so it posts on the project's issues whoever its person is.
// No other token gets there by its list while its person doesn't see the project.
func TestAPrivateProjectsDaemonPostsOnItsIssuesForAPersonWhoDoesNotSeeThem(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{})
	const (
		own     = "the private project's daemon"
		named   = "another token that names the private project"
		another = "the public project's daemon"
		results = "a CI run's results token for the private project"
	)
	daemon, other := testserver.LiveDaemonTokenOf(rig.Caller.Jkt, apitest.PrivateTestProject), testserver.LiveDaemonTokenOf(rig.Caller.Jkt, apitest.BrokerTestProject)
	names, ci := apitest.LiveNamedToken(rig.Caller.Jkt), apitest.ResultsOnlyToken(rig.Caller.Jkt, apitest.PrivateTestProject)
	daemon.Person, other.Person, names.Person, ci.Person = apitest.UnlistedPerson, apitest.UnlistedPerson, apitest.UnlistedPerson, apitest.UnlistedPerson
	names.Projects = []string{apitest.PrivateTestProject}
	rig.Broker.Says(own, daemon)
	rig.Broker.Says(another, other)
	rig.Broker.Says(named, names)
	rig.Broker.Says(results, ci)

	issue := rig.Private.Issue
	remark := map[string]any{"body": "A word on the issue."}
	notice := map[string]any{"body": "A notice.\n\n<!-- legion-outbox:7 -->",
		"actor": model.Actor{Kind: "session", ID: core.LegionDaemonSessionPrefixForTest + apitest.PrivateTestProject}}
	for _, write := range []struct {
		name, path string
		body       map[string]any
	}{
		{"a comment on v1", "/api/v1/issues/" + issue + "/comments", remark},
		{"a comment on v2", "/api/v2/issues/" + issue + "/comments", remark},
		{"a notice", "/api/v2/issues/" + issue + "/notice-comments", notice},
		{"a file on v1", "/api/v1/issues/" + issue + "/artifacts", nil},
		{"a file on v2", "/api/v2/issues/" + issue + "/artifacts", nil},
	} {
		send := func(token, key string) *httptest.ResponseRecorder {
			t.Helper()
			var request *http.Request
			if write.body == nil {
				request = rig.Caller.PresentingUpload(t, write.path, token, key+".bin", "application/octet-stream", []byte(key))
			} else {
				request = rig.Caller.Presenting(t, http.MethodPost, write.path, token, write.body)
			}
			request.Header.Set(contracts.IdempotencyKeyHeader, key)
			return rig.Serve(request)
		}
		key := uuid.NewString()
		if first := send(own, key); first.Code != http.StatusCreated {
			t.Errorf("%s by %s: %d %s, want 201", write.name, own, first.Code, first.Body)
		} else if again := send(own, key); again.Code != http.StatusCreated || !apitest.Replayed(again) {
			t.Errorf("%s by %s, sent again: %d (replayed %t) %s, want 201 again", write.name, own, again.Code, apitest.Replayed(again), again.Body)
		}
		for _, token := range []string{named, another, results} {
			if refused := send(token, uuid.NewString()); refused.Code != http.StatusForbidden && refused.Code != http.StatusNotFound {
				t.Errorf("%s by %s: %d %s, want a refusal", write.name, token, refused.Code, refused.Body)
			}
		}
	}

	check := rig.Send(t, own, http.MethodPost, "/api/v2/me/capability-checks",
		map[string]any{"command": "dispatch_comment", "targets": map[string]string{"issue": issue}, "policy": remark})
	apitest.RequireTaken(t, own+" asks whether it may comment", check, http.StatusOK)
	if verdict := apitest.DecodeBody[struct{ Decision string }](t, check).Decision; verdict != "allowed" {
		t.Errorf("%s asks whether it may comment: %q, want allowed: %s", own, verdict, check.Body)
	}
}
