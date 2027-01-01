//go:build testhooks

package legion_test

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

func TestTheV2HandoffBodiesReadAnswersAsTheV1Read(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "BODY", "Handoff bodies", "spec")
	other := apitest.CreateInteractionIssue(t, handler, "ELSE", "Another issue's handoffs", "spec")
	planned := apitest.RecordedHandoff(t, handler, issue.Key, "plan", `{"step":"plan"}`)
	implemented := apitest.RecordedHandoff(t, handler, issue.Key, "implement", `{"summary":"Shipped the **parser**."}`)
	foreign := apitest.RecordedHandoff(t, handler, other.Key, "plan", `{"step":"another issue's plan"}`)
	large := make([]string, 5)
	for index := range large {
		large[index] = apitest.RecordedHandoff(t, handler, issue.Key, "large", handoffBodySentAs(t, strconv.Itoa(index), 250_000)).ID
	}
	for _, read := range []struct {
		name           string
		ids            []string
		answered, left int
	}{
		{"two of its handoffs, another issue's and an id no handoff has", []string{implemented.ID, foreign.ID, uuid.NewString(), planned.ID}, 4, 0},
		{"five bodies of which four fit", large, 4, 1},
	} {
		for _, trees := range []bool{false, true} {
			t.Run(read.name+", trees "+strconv.FormatBool(trees), func(t *testing.T) {
				path := "/issues/" + issue.Key + "/handoffs/bodies?ids=" + strings.Join(read.ids, ",")
				v1 := apitest.TreesRequest(t, handler, "/api/v1"+path, trees)
				if answer := decodeHandoffBodies(t, v1); !trees && (len(answer.Bodies) != read.answered || len(answer.Left) != read.left) {
					t.Fatalf("/api/v1 answers %d bodies and leaves %d, want %d and %d", len(answer.Bodies), len(answer.Left), read.answered, read.left)
				}
				v2 := apitest.TreesRequest(t, handler, "/api/v2"+path, trees)
				if v2.Code != http.StatusOK || v2.Body.String() != v1.Body.String() {
					t.Errorf("/api/v2 answers %d %.300s\nwant what /api/v1 answers\n%.300s", v2.Code, v2.Body.String(), v1.Body.String())
				}
			})
		}
	}
}

func TestTheV2HandoffBodiesReadRefusesWhatTheV1ReadRefuses(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "BODY", "Handoff bodies", "spec")
	planned := apitest.RecordedHandoff(t, handler, issue.Key, "plan", `{"step":"plan"}`).ID
	reviewed := apitest.RecordedHandoff(t, handler, issue.Key, "review", `{"verdict":"approve"}`).ID
	tooMany := make([]string, contracts.HandoffBodiesMaxIDs+1)
	for index := range tooMany {
		tooMany[index] = uuid.NewString()
	}
	const missing = "BODY-999"
	for _, row := range []struct {
		name, key, query string
		status           int
		v1, v2           apicode.Code
	}{
		{"no ids", issue.Key, "", http.StatusBadRequest, apicode.InvalidQuery, apicode.InvalidQuery},
		{"an empty ids", issue.Key, "?ids=", http.StatusBadRequest, apicode.InvalidQuery, apicode.InvalidQuery},
		{"ids given twice", issue.Key, "?ids=" + planned + "&ids=" + reviewed, http.StatusBadRequest, apicode.InvalidQuery, apicode.InvalidQuery},
		{"an empty id", issue.Key, "?ids=" + planned + ",," + reviewed, http.StatusBadRequest, apicode.InvalidQuery, apicode.InvalidQuery},
		{"too many ids", issue.Key, "?ids=" + strings.Join(tooMany, ","), http.StatusBadRequest, apicode.InvalidQuery, apicode.InvalidQuery},
		{"an id asked twice", issue.Key, "?ids=" + planned + "," + strings.ToUpper(planned), http.StatusBadRequest, apicode.InvalidQuery, apicode.InvalidQuery},
		{"an id that is no uuid", issue.Key, "?ids=" + planned + ",not-a-uuid", http.StatusBadRequest, apicode.HandoffIDInput, apicode.HandoffIDInput},
		{"no ids of a key no issue has", missing, "", http.StatusBadRequest, apicode.InvalidQuery, apicode.InvalidQuery},
		{"a key no issue has", missing, "?ids=" + planned, http.StatusNotFound, apicode.NotFound, apicode.IssueNotFound},
	} {
		t.Run(row.name, func(t *testing.T) {
			read := func(version string) *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, handler, http.MethodGet, version+"/issues/"+row.key+"/handoffs/bodies"+row.query, nil, "alice")
			}
			apitest.RequireRefused(t, read("/api/v1"), row.status, row.v1.V1Name())
			apitest.RequireRefused(t, read("/api/v2"), row.status, row.v2.Name())
		})
	}
}
