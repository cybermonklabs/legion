//go:build testhooks

package issues_test

import (
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAReaderWithAHiddenProjectGetsThePrioritySideOfTheStatistics(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	for number, priority := range []int{2, 2, 2, 2, 1} {
		rig.Issue(t, apitest.BrokerTestProject, fmt.Sprintf("Issue %d of priority %d", number, priority), map[string]any{"priority": priority})
	}
	rig.MakePrivate(t)
	apitest.SeedExec(t, rig.Database, "gather the statistics of the priorities", `analyze issue_resolved`)
	ctx := core.WithHeldViewerForTest(testserver.AsRequest(rig.Served), model.Viewer{Open: true, Sees: []string{apitest.BrokerTestProject}})
	for level, drops := range map[int16]bool{2: true, 1: false} {
		if got := core.ServerPrioritySideDropsForTest(rig.Served.Server, ctx, []int16{level}, false); got != drops {
			t.Errorf("a filter on priority %d, which holds more than half of the issues=%t, drops the others=%t", level, drops, got)
		}
	}
}
