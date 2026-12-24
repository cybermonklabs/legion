//go:build !race && testhooks

package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// to running none inside the window (refuseAdvisoryReadsInXidWindow): those reads are queries,

const advisoryStatement = "set local statement_timeout = '500ms'"

const xidDeliverySessions = `[{"session_id":"s1","title":"planner","dir":"/w/legion","machine_id":"m1","roles":[],"capabilities":["aside","btw","steer"],"last_seen":42}]`

func xidSessionReply(t *testing.T, h http.Handler, path string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	body["actor"] = map[string]any{"kind": "session", "id": "s1"}
	return bearerRequest(t, h, http.MethodPost, path, body)
}

func xidCitingBody(text, issueKey string) string {
	return text + " " + issueKey + " says so, and #migration-scope is the block to read."
}
