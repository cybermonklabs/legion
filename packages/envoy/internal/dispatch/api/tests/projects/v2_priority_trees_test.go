//go:build testhooks

package projects_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
)

func TestAV2PriorityListCarriesEachDescriptionsTree(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewTestHandlerWithStore(t)
	written := strings.Repeat("*a ", 4_000) + "b" + strings.Repeat(" c*", 4_000)
	priorityTreesRequest(t, handler, http.MethodPost, "/api/v1/priorities",
		map[string]any{"id": "nested-deep", "title": "Nested deep", "description": written}, http.StatusCreated)

	requireTextTree(t, "the /api/v2 listing",
		displaymodel.DisplayTree(apitest.TreeAt(t, handler, "/api/v2/priorities", "items.0.description_tree")), written)
}
