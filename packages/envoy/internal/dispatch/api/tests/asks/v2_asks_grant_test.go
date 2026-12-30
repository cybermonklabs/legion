//go:build testhooks

package asks_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func TestEachStatementOfTheAskListWorksOutTheCallersGrantOnce(t *testing.T) {
	t.Parallel()
	probe := newRelationProbe()
	handler, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Tracer: probe})
	testserver.OpenAskAs(t, handler, apitest.RoutedIssueKey(t, handler, ""), "s1", "How often is the grant worked out?")
	read := asOfProbeRead{route: apitest.V2AsksRoute, target: "/api/v2/asks?project=TEST", caller: "alice"}
	request := httptest.NewRequestWithContext(context.WithValue(t.Context(), probedRead{}, read), http.MethodGet, read.target, nil)
	request.Header.Set("X-Dispatch-User", read.caller)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", read.target, response.Code, response.Body.String())
	}
	if listed := apitest.DecodeBody[api.AskListV2ForTest](t, response); listed.Count != 1 || len(listed.Items) != 1 {
		t.Fatalf("GET %s counts %d asks and lists %d, want the one ask", read.target, listed.Count, len(listed.Items))
	}
	var grants []float64
	for _, statement := range probe.Recorded() {
		if !strings.Contains(statement.sql, "from asks a") || !strings.Contains(statement.sql, "jsonb_to_record") {
			continue
		}
		var raw []byte
		if err := database.Pool.QueryRow(t.Context(), "explain (analyze, timing off, format json) "+statement.sql, apitest.DismissedScaleArgs(statement.args)...).Scan(&raw); err != nil {
			t.Fatalf("explain %s: %v", statement.sql, err)
		}
		var worked float64
		for _, node := range explaintest.Nodes(t, explaintest.OnePlan(t, raw)) {
			if node.FunctionName == "jsonb_to_record" && strings.HasPrefix(node.Alias, "credential") {
				worked += node.Loops
			}
		}
		grants = append(grants, worked)
	}
	if want := []float64{1, 1}; !slices.Equal(grants, want) {
		t.Errorf("the count and the page of GET %s work the caller's grant out %v times, want %v", read.target, grants, want)
	}
}
