//go:build testhooks

package delivery_test

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestADeliveryReadListsTheUnownedIssueBelowAHiddenP0(t *testing.T) {
	t.Parallel()
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Admins: []string{apitest.AccessAdmin}})
	f := testserver.AccessFixture{Handler: handler, Database: database, Deps: deps}
	testserver.SeedMember(t, database, deps, apitest.AccessOwner, "full", "")
	testserver.SeedMember(t, database, deps, apitest.AccessFull, "full", "")
	visible, hidden := f.Project(t, "BELOWP"), f.Project(t, "HIDEP")
	testserver.SeedMember(t, database, deps, apitest.AccessRestricted, "restricted", "BELOWP")
	apitest.SeedExec(t, database, "make the parent a P0", `update issues set priority = 0 where key = $1`, hidden)
	apitest.SeedExec(t, database, "file the visible issue below it", `update issues set priority = null, parent_key = $2 where key = $1`, visible, hidden)
	f.MakePrivate(t, "HIDEP")

	want := []delivery.UnownedIssue{{Key: visible, Title: "Work of BELOWP"}}
	now := time.Now()
	for _, login := range []string{apitest.AccessFull, apitest.AccessRestricted} {
		reader := model.BrowserActor(login)
		viewer, err := served.ViewerOf(t.Context(), reader)
		if err != nil {
			t.Fatalf("read what %s sees: %v", login, err)
		}
		reader.Viewer = &viewer
		population, err := served.ReadDeliveryPopulation(served.RequestContext(core.SocketReaderContextForTest(t.Context(), reader)),
			delivery.DeliverySettings{}, now.Add(-time.Hour), now, nil, false)
		if unowned := core.DeliveryPopulationUnownedP0ForTest(&population); err != nil || !slices.Equal(unowned, want) {
			t.Errorf("the unowned P0 issues of %s = %+v, %v; want %+v", login, unowned, err, want)
		}
	}
}
