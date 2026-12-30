//go:build testhooks

package issues_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

func TestAnUnpagedListingIsStreamedToAReaderWithAHiddenProject(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, rig.Database, rig.Deps, "bob", "full", "")
	const rows = 4
	for row := range rows {
		rig.Issue(t, apitest.BrokerTestProject, fmt.Sprintf("Row %d %s", row, strings.Repeat("of the listing ", 20)), nil)
	}
	hidden := rig.Issue(t, apitest.PrivateTestProject, "A row of the hidden project", nil)
	rig.MakePrivate(t)

	*api.ServerIssueStreamBlockSizeForTest(rig.Served) = rows / 2
	response := httptest.NewRecorder()
	early := ""
	*api.ServerIssueStreamBeforeFetchForTest(rig.Served) = func(_ context.Context, fetch int, _ pgx.Tx) error {
		if fetch == 2 {
			early = response.Body.String()
		}
		return nil
	}
	rig.Handler.ServeHTTP(response, apitest.NewDispatchRequest(t, http.MethodGet, "/api/v1/issues", nil, "bob"))
	apitest.RequireTaken(t, "list the issues", response, http.StatusOK)
	if !strings.HasPrefix(early, `[{`) {
		t.Errorf("before the second fetch the reader holds %q, want the first block's rows", early)
	}
	if issues := apitest.DecodeBody[[]displaymodel.IssueSummary](t, response); len(issues) != rows {
		t.Errorf("the listing answered %d issues, want the visible project's %d", len(issues), rows)
	}
	if strings.Contains(response.Body.String(), hidden) {
		t.Errorf("the listing names %s, an issue of the hidden project", hidden)
	}
}
