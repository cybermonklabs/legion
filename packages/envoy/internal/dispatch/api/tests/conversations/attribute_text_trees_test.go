//go:build testhooks

package conversations_test

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func TestAReasonAndADescriptionCarryTheirTreesOnlyUnderTheHeader(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewComponentTreeServer(t)
	const (
		reason      = "Hiring, **not** code: see dispatch://CORE-1."
		description = "Ship the *daemon* first.\n\nThen the rest."
	)
	issue := apitest.CreateComponentIssue(t, handler, "Process work", nil, map[string]any{"mode": "none", "reason": reason})
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/priorities", map[string]any{
		"id": "ship-the-daemon", "title": "Ship the daemon", "description": description,
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create the priority: status=%d body=%s", created.Code, created.Body.String())
	}

	for _, test := range []struct {
		name                                string
		version                             core.ApiVersionForTest
		pattern, target, textPath, treePath string
	}{
		{"an issue's reason for touching no component", core.ApiV1ForTest, "/api/v1/issues/{key}",
			"/api/v1/issues/" + issue.Key, "components.reason", "components_reason_tree"},
		{"a Not architectural row's reason", core.ApiV1ForTest, "/api/v1/projects/{key}/architecture",
			"/api/v1/projects/CORE/architecture", "not_architectural.0.reason", "not_architectural.0.reason_tree"},
		{"a priority's description", core.ApiV2ForTest, "/api/v2/priorities",
			"/api/v2/priorities", "items.0.description", "items.0.description_tree"},
	} {
		t.Run(test.name, func(t *testing.T) {
			apitest.RequireDisplayTree(t, handler, test.target, test.textPath, test.treePath)
			node, _ := testserver.ReadOpenAPITreeOf(t, test.version)
			document, _ := node.(map[string]any)
			apitest.RequireTreeInAnswerSchema(t, document, test.pattern, test.treePath)
		})
	}
}
