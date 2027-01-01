//go:build testhooks

package routes_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func listedClaimRow(s *core.Server) core.RouteRow {
	row := listedHoldRow(s)
	row.Pattern, row.Resource, row.By, row.Query = "/made-up-claims/{key}", "made-up-claims", core.CaseChoice{}, nil
	row.Cases = core.Cases{"claim": {Entry: row.Cases["claim"].Entry}}
	return row
}

// The line of a request at a route with cases names the case by the table's word for it, whoever
// refused the request once its case was known, and no line names what the request sent for one.
func TestTheAccessLineNamesTheCaseOfARoute(t *testing.T) {
	t.Parallel()
	logged, logger := apitest.ServerLog()
	server, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Register: registerBeside(listedReadRow, listedHoldRow, listedClaimRow), Logger: logger})
	issue := testserver.CreateTestIssue(t, server, "CASED", "Cases in the log")
	run := *api.ServerGoingWritesForTest(served)
	const holds, claims = "/api/v2/made-up-holds", "/api/v2/made-up-claims/{key}"
	for _, row := range []struct {
		name          string
		handler       http.Handler
		target, login string
		route         string
		status        int
		word          string
	}{
		{"an entry's answer", server, holds + "?hold=claim&issue=" + issue, "alice", holds, http.StatusOK, "claim"},
		{"an entry's refusal", server, holds + "?hold=subscription&session_id=ses_1&issue=CASED-99", "alice", holds, http.StatusNotFound, "subscription"},
		{"the switch's refusal of a field", server, holds + "?hold=claim", "alice", holds, http.StatusBadRequest, "claim"},
		{"a case outside the list of a run", run, holds + "?hold=subscription&session_id=ses_1&issue=" + issue, "alice", holds, http.StatusNotFound, "subscription"},
		{"the gates' refusal before the case is known", server, holds + "?hold=claim&issue=" + issue, "", holds, http.StatusUnauthorized, ""},
		{"a case that the route does not have", server, holds + "?hold=lease&issue=" + issue, "alice", holds, http.StatusBadRequest, ""},
		{"the gates' refusal at a route with one case", server, "/api/v2/made-up-claims/" + issue, "", claims, http.StatusUnauthorized, "claim"},
		{"a route without cases", server, "/api/v2/issues/" + issue + "/claim", "alice", "/api/v2/issues/{key}/claim", http.StatusOK, ""},
	} {
		answer := apitest.DispatchRequest(t, row.handler, http.MethodDelete, row.target, nil, row.login)
		if answer.Code != row.status {
			t.Errorf("%s: DELETE %s answered %d %s, want %d", row.name, row.target, answer.Code, answer.Body, row.status)
		}
		line := lastAccessLine(t, logged, row.route)
		var refused struct {
			Code string `json:"code"`
		}
		if json.Valid(answer.Body.Bytes()) {
			if err := json.Unmarshal(answer.Body.Bytes(), &refused); err != nil {
				t.Fatalf("%s: read the code of %s: %v", row.name, answer.Body, err)
			}
		}
		if code := accesslogtest.Field(line, "code"); code != refused.Code {
			t.Errorf("%s: the line names the code %q, and the answer %q: %s", row.name, code, refused.Code, line)
		}
		named, words := "", 0
		for at, member := range accesslogtest.Members(line) {
			if member[0] != "case" {
				continue
			}
			named, words = member[1], words+1
			if before := accesslogtest.Members(line)[at-1][0]; before != "route" {
				t.Errorf("%s: the case stands after %s, want it beside the route: %s", row.name, before, line)
			}
		}
		if named != row.word || (words > 0) != (row.word != "") {
			t.Errorf("%s: the line names the case %q, want %q: %s", row.name, named, row.word, line)
		}
	}
}
