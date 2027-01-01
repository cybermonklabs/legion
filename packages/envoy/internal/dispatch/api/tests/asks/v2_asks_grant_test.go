//go:build testhooks

package asks_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	askroutes "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks/routes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/explaintest"
)

func TestEachStatementOfTheAskListWorksOutTheCallersGrantOnce(t *testing.T) {
	t.Parallel()
	probe := newRelationProbe()
	handler, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Tracer: probe})
	issue := apitest.RoutedIssueKey(t, handler, "")
	for _, question := range []string{"How often is the grant worked out?", "And for a second ask?"} {
		testserver.OpenAskAs(t, handler, issue, "s1", question)
	}
	read := asOfProbeRead{route: apitest.V2AsksRoute, target: "/api/v2/asks?project=TEST", caller: "alice"}
	request := httptest.NewRequestWithContext(context.WithValue(t.Context(), probedRead{}, read), http.MethodGet, read.target, nil)
	request.Header.Set("X-Dispatch-User", read.caller)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", read.target, response.Code, response.Body.String())
	}
	if listed := apitest.DecodeBody[askroutes.AskListV2](t, response); listed.Count != 2 || len(listed.Items) != 2 {
		t.Fatalf("GET %s counts %d asks and lists %d, want both asks", read.target, listed.Count, len(listed.Items))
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
