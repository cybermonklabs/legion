//go:build testhooks

package conversations_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/envoy"
)

func TestASubscriberFollowingTheNewIssueFormIsListedAndRemovable(t *testing.T) {
	t.Parallel()
	const (
		oldForm = "notifications.dispatch.issue.TEST-1.>"
		newForm = "notifications.dispatch.issue.TEST.TEST-1.>"
	)
	envoyURL, _ := testserver.NewFakeListener(t, map[string][]string{
		"old-form":      {oldForm},
		"new-form":      {newForm},
		"other-issue":   {"notifications.dispatch.issue.TEST.TEST-2.>"},
		"wrong-project": {"notifications.dispatch.issue.OTHER.TEST-1.>"},
	}, []map[string]any{
		{"session_id": "old-form", "last_seen": 1800000000000},
		{"session_id": "new-form", "last_seen": 1800000000001},
	})
	s := api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{Envoy: envoy.New(envoyURL)}})

	response := httptest.NewRecorder()
	rows, ok := api.ServerSubscribersOfForTest(s, response, httptest.NewRequest(http.MethodGet, "/api/v1/issues/TEST-1/subscribers", nil), issues.IssueSubjectsForTest("", "TEST-1")...)
	if !ok {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	got := make(map[string]conversationkit.SubscriberForTest, len(rows))
	for _, row := range rows {
		got[row.SessionID] = row
	}
	for _, id := range []string{"old-form", "new-form"} {
		row, ok := got[id]
		if !ok {
			t.Errorf("subscriber %s is not listed for TEST-1; rows %+v", id, rows)
			continue
		}
		if !row.Removable {
			t.Errorf("subscriber %s is listed as not removable (via %q); rows %+v", id, row.Via, rows)
		}
	}
	for _, id := range []string{"other-issue", "wrong-project"} {
		if _, ok := got[id]; ok {
			t.Errorf("subscriber %s is listed for TEST-1, which it does not follow; rows %+v", id, rows)
		}
	}
}
