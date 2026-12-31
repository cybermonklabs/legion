//go:build testhooks

package conversations_test

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

func TestAReasonAndADescriptionCarryTheirTreesOnlyUnderTheHeader(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewComponentTreeServer(t)
	const (
		reason      = "Hiring, **not** code: see dispatch://CORE-1."
		description = "Ship the *daemon* first.\n\nThen the rest."
	)
	issue := apitest.CreateComponentIssue(t, handler, "Process work", nil, map[string]any{"mode": "none", "reason": reason})
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/priorities", map[string]any{
		"id": "ship-the-daemon", "title": "Ship the daemon", "description": description,
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create the priority: status=%d body=%s", created.Code, created.Body.String())
	}

	node, _ := testserver.ReadOpenAPITree(t, apptest.RenderedOpenAPI)
	document, _ := node.(map[string]any)
	for _, test := range []struct{ name, pattern, target, textPath, treePath string }{
		{"an issue's reason for touching no component", "/api/v1/issues/{key}",
			"/api/v1/issues/" + issue.Key, "components.reason", "components_reason_tree"},
		{"a Not architectural row's reason", "/api/v1/projects/{key}/architecture",
			"/api/v1/projects/CORE/architecture", "not_architectural.0.reason", "not_architectural.0.reason_tree"},
		{"a priority's description", "/api/v1/priorities",
			"/api/v1/priorities", "priorities.0.description", "priorities.0.description_tree"},
	} {
		t.Run(test.name, func(t *testing.T) {
			apitest.RequireDisplayTree(t, handler, test.target, test.textPath, test.treePath)
			apitest.RequireTreeInAnswerSchema(t, document, test.pattern, test.treePath)
		})
	}
}
