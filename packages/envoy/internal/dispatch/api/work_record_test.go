package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestWorkRecordReadKeepsPersonalTokenScopeAndProjectVisibility(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	visible := rig.issue(t, brokerTestProject, "A visible work record", nil)
	private := rig.issue(t, privateTestProject, "A private work record", nil)
	rig.makePrivate(t)
	visiblePath := "/api/v2/issues/" + visible + "/work-record"
	privatePath := "/api/v2/issues/" + private + "/work-record"

	withoutPerson := mintPersonalToken(t, rig.handler, brokerTestPerson, "read without person", []string{model.ScopeRead})
	refused := agentRequest(t, rig.handler, http.MethodGet, visiblePath, nil, withoutPerson.Token)
	if code, _ := refusalOf(t, refused); refused.Code != http.StatusForbidden || code != apicode.StatusWriteNotPermitted.Name() {
		t.Fatalf("read-only personal token without person: status=%d body=%s, want 403 %s", refused.Code, refused.Body, apicode.StatusWriteNotPermitted.Name())
	}

	browser := rig.asPerson(t, http.MethodGet, privatePath, nil)
	requireTaken(t, "project owner at a browser", browser, http.StatusOK)
	if record := decodeBody[engineevent.EngineWorkRecord](t, browser); record.IssueKey != private {
		t.Fatalf("owner's work record names %q, want %q", record.IssueKey, private)
	}

	for _, row := range []struct {
		name   string
		scopes []string
	}{
		{"person", []string{model.ScopePerson}},
		{"read and person", []string{model.ScopeRead, model.ScopePerson}},
	} {
		t.Run(row.name, func(t *testing.T) {
			token := mintPersonalToken(t, rig.handler, brokerTestPerson, row.name, row.scopes)
			read := agentRequest(t, rig.handler, http.MethodGet, visiblePath, nil, token.Token)
			requireTaken(t, "personal token reading a visible issue", read, http.StatusOK)
			if record := decodeBody[engineevent.EngineWorkRecord](t, read); record.IssueKey != visible {
				t.Fatalf("work record names %q, want %q", record.IssueKey, visible)
			}
			hidden := agentRequest(t, rig.handler, http.MethodGet, privatePath, nil, token.Token)
			if code, _ := refusalOf(t, hidden); hidden.Code != http.StatusNotFound || code != apicode.IssueNotFound.Name() {
				t.Fatalf("personal token reading a private issue: status=%d body=%s, want 404 %s", hidden.Code, hidden.Body, apicode.IssueNotFound.Name())
			}
		})
	}
}
