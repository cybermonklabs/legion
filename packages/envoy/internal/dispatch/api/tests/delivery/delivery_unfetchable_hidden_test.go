//go:build testhooks

package delivery_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestTheUnfetchableCountLeavesOutAPullRequestHiddenFromItsReader(t *testing.T) {
	t.Parallel()
	f := newItemConsumerFixture(t)
	apitest.SeedExec(t, f.Database, "store that GitHub gives neither pull request", `update delivery_pull_requests
		set unfetchable_at = now(), unfetchable_reason = 'gone' where repo = $1 and number in (7101, 7105)`, itemConsumerRepo)
	f.MakePrivate(t, "ITEMHIDE")
	deps := f.Deps
	deps.Store = storetest.Request(t, f.Database)
	served := testserver.DirectServer(deps)
	for _, read := range []struct {
		login string
		want  int
	}{{apitest.AccessFull, 1}, {apitest.AccessRestricted, 1}, {apitest.AccessOwner, 2}} {
		reader := model.BrowserActor(read.login)
		viewer, err := served.ViewerOf(t.Context(), reader)
		if err != nil {
			t.Fatalf("read what %s sees: %v", read.login, err)
		}
		reader.Viewer = &viewer
		population, err := served.ReadDeliveryPopulation(served.RequestContext(core.SocketReaderContextForTest(t.Context(), reader)),
			apitest.PipelineSettings(), f.at.Add(-time.Hour), f.at, nil, false)
		if err != nil {
			t.Fatalf("read the rows as %s: %v", read.login, err)
		}
		if got := core.DeliveryPopulationUnfetchableForTest(&population); got != read.want {
			t.Errorf("%s counts %d unfetchable pull requests, want %d", read.login, got, read.want)
		}
	}
}
