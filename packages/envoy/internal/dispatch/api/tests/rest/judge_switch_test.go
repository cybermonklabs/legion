//go:build testhooks

package rest_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

// The judge reads through a route with cases exactly what it reads at the address of the case: its
// query is compared once the switch has taken the issue out of it, and with one key more it is
// refused as there.
func TestTheJudgeReadsThroughASwitchWhatItReadsAtTheRouteOfTheCase(t *testing.T) {
	t.Parallel()
	f := newJudgeDispatchFixture(t)
	issue := f.rig.Issue(t, apitest.BrokerTestProject, "Judge switch", map[string]any{"spec": "# Read by the judge"})
	entry := testserver.ServedRow(t, f.rig.Served, http.MethodGet, "/issues/{key}/artifacts")
	handler := testserver.BesideRows(f.rig.Served, f.rig.Handler, core.RouteRowForTest{
		Method: http.MethodGet, Pattern: "/made-up-documents", Versions: core.OnlyV2ForAPI, Shape: entry.Shape, List: entry.List,
		Query: testserver.WithParameters(entry.Query, "issue"), By: core.CaseChoice{Sent: []string{"issue"}},
		Cases: core.Cases{"issue": {Entry: entry, Path: map[string]string{"key": "issue"}}},
	})
	read := func(target string) *httptest.ResponseRecorder {
		t.Helper()
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, f.Class(judgeFixtureService).Request(t, http.MethodGet, target, nil))
		return answer
	}
	for _, query := range []struct {
		text   string
		status int
	}{
		{"include=text&slug=spec", http.StatusOK},
		{"include=text&slug=spec&include_deleted=true", http.StatusUnauthorized},
		{"include=text", http.StatusUnauthorized},
	} {
		old := read("/api/v2/issues/" + issue + "/artifacts?" + query.text)
		switched := read("/api/v2/made-up-documents?issue=" + issue + "&" + query.text)
		if old.Code != query.status || switched.Code != old.Code || switched.Body.String() != old.Body.String() {
			t.Errorf("?%s: the switch answered %d %s\nthe route of the case %d %s\nwant %d", query.text, switched.Code, switched.Body.String(), old.Code, old.Body.String(), query.status)
		}
	}
}
