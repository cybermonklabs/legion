//go:build testhooks

package access_test

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func holdRequestConnections(t *testing.T, pool *store.Pool) (release func()) {
	t.Helper()
	horizon, err := pool.Horizon()
	if err != nil {
		t.Fatalf("open the pool of the requests' safe horizon: %v", err)
	}
	shared, observations := storetest.HoldConnections(t, pool, 0), storetest.HoldConnections(t, horizon, 0)
	return func() { shared(); observations() }
}

func holdLiveConnections(t *testing.T, pool *store.Pool) (release func()) {
	t.Helper()
	live, err := pool.LivePoolForTest()
	if err != nil {
		t.Fatalf("open the live pages' pool: %v", err)
	}
	return storetest.HoldConnections(t, live, 0)
}

// TestAnOpenPageIsServedWhileRequestsHoldEveryConnection: requests hold every connection that a request can
// use. A page that is open already still gets each new event and the changed board, and what it asks for
// next, which its socket reads for it: the events since an earlier one, and the board of another project.
func TestAnOpenPageIsServedWhileRequestsHoldEveryConnection(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	elsewhere, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database})
	apitest.SeedLegionBoards(t, elsewhere, database, time.Now().UTC(), "HUB", "OTHER")
	notices := apitest.NewNoticeHub(database)
	served := storetest.Reopened(t, database, func(*pgxpool.Config) {})
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{Store: served, Notices: notices.Hub, Clock: clock.Real()}, nil)
	notices.Run(t)
	page := func() *testserver.SocketClient {
		return rig.DialBuild(t, "dev", apitest.AsUser("alice")).ServedBy(database)
	}
	feed, board, later := page(), page(), page()
	opened := testserver.SubscribeEvents(t, feed, "feed", nil)
	board.Send(t, testserver.DeliverySubscribe("board", testserver.LegionView("HUB")))
	board.Snapshot(t, "board")

	holdRequestConnections(t, served.Pool)
	const title = "Changed while requests hold every connection"
	apitest.ChangeIssue(t, elsewhere, "HUB-4", map[string]any{"title": title}, "alice")

	_, changed := testserver.EventOfType(t, feed, "feed", "issue.updated")
	testserver.RequireBoardTitles(t, "the open board's delta", board.Delta(t, "board").Set["columns"], map[string]string{"HUB-4": title})

	testserver.SubscribeEvents(t, later, "since", &opened)
	if _, replayed := testserver.EventOfType(t, later, "since", "issue.updated"); replayed.ID != changed.ID {
		t.Errorf("the events since %d replay the change %d, want %d", opened, replayed.ID, changed.ID)
	}
	board.Send(t, testserver.DeliverySubscribe("other", testserver.LegionView("OTHER")))
	board.Snapshot(t, "other")
}
