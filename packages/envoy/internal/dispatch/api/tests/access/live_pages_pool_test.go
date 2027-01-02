//go:build testhooks

package access_test

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/connwait"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func holdLiveConnections(t *testing.T, pool *store.Pool) (release func()) {
	t.Helper()
	live, err := pool.LivePoolForTest()
	if err != nil {
		t.Fatalf("open the live pages' pool: %v", err)
	}
	return storetest.HoldConnections(t, live, 0)
}

type ordinaryAcquires struct {
	live    *pgxpool.Pool
	watches atomic.Bool
	mu      sync.Mutex
	stacks  []string
}

func (*ordinaryAcquires) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (*ordinaryAcquires) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (o *ordinaryAcquires) TraceAcquireStart(ctx context.Context, pool *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	if o.watches.Load() && pool != o.live {
		o.mu.Lock()
		defer o.mu.Unlock()
		o.stacks = append(o.stacks, string(debug.Stack()))
	}
	return ctx
}

func (*ordinaryAcquires) TraceAcquireEnd(context.Context, *pgxpool.Pool, pgxpool.TraceAcquireEndData) {
}

func (o *ordinaryAcquires) requireNone(t *testing.T) {
	t.Helper()
	o.mu.Lock()
	defer o.mu.Unlock()
	if len(o.stacks) != 0 {
		t.Errorf("%d statements for the open pages asked for a connection that requests use, the first here:\n%s", len(o.stacks), o.stacks[0])
	}
}

// TestAnOpenPageIsServedWhileRequestsHoldEveryConnection: requests hold every connection that a request can
// use. The open pages of a full member and of a limited one still get each new event and the changed board,
// and what they ask for next, which their sockets read for them: the events since an earlier one, the board
// of another project and the state of an issue. One event is a run of a step, which a limited member's page
// asks the request pool about. No statement for the pages asks for a connection of the requests.
// That is a check of its own, because a page that gives up such a read makes another, and is late, not silent.
func TestAnOpenPageIsServedWhileRequestsHoldEveryConnection(t *testing.T) {
	t.Parallel()
	const full, limited = "alice", "bob@example.com"
	database := storetest.Open(t)
	elsewhere, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database})
	apitest.SeedLegionBoards(t, elsewhere, database, time.Now().UTC(), "HUB", "OTHER")
	for _, project := range []string{"HUB", "OTHER"} {
		testserver.SeedMember(t, database, deps, limited, "restricted", project)
	}
	notices := apitest.NewNoticeHub(database)
	asked := &ordinaryAcquires{}
	served := storetest.Reopened(t, database, func(config *pgxpool.Config) { config.ConnConfig.Tracer = asked })
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{
		Store: served, Notices: notices.Hub, Clock: clock.Real(),
		Register: func(mux api.RouteMux, lifetime context.Context, deps core.Deps) *api.ServerForTest {
			deps.Requests = storetest.RequestAsReleased(t, served)
			return apptest.RegisterModules(mux, lifetime, deps)
		},
	}, nil)
	notices.Run(t)
	page := func(login string) *testserver.SocketClient {
		return rig.DialBuild(t, "dev", apitest.AsUser(login)).ServedBy(database)
	}
	type reader struct {
		login                    string
		feed, board, later, next *testserver.SocketClient
		opened                   int64
	}
	var readers []*reader
	for _, login := range []string{full, limited} {
		r := &reader{login: login, feed: page(login), board: page(login), later: page(login), next: page(login)}
		r.opened = testserver.SubscribeEvents(t, r.feed, "feed", nil)
		r.board.Send(t, testserver.DeliverySubscribe("board", testserver.LegionView("HUB")))
		r.board.Snapshot(t, "board")
		readers = append(readers, r)
	}

	live, err := served.Pool.LivePoolForTest()
	if err != nil {
		t.Fatalf("open the live pages' pool: %v", err)
	}
	storetest.HoldRequestConnections(t, served.Pool)
	asked.live = live
	asked.watches.Store(true)
	defer asked.requireNone(t)
	const title = "Changed while requests hold every connection"
	apitest.ChangeIssue(t, elsewhere, "HUB-4", map[string]any{"title": title}, full)
	said := apitest.CreateThreadComment(t, elsewhere, "HUB-4", map[string]any{"body": "The crane is up.", "actor": apitest.SessionActor()}, "")
	run := uuid.NewString()
	apitest.PutStepOK(t, elsewhere, "HUB-4", run, apitest.ImplementerStart(apitest.DaemonSessionOf("HUB")))

	for _, r := range readers {
		_, changed := testserver.EventOfType(t, r.feed, "feed", "issue.updated")
		_, commented := testserver.EventOfType(t, r.feed, "feed", "comment.created")
		if !bytes.Contains(commented.Payload, []byte(said.ID)) {
			t.Errorf("%s got the comment %s, want %s", r.login, commented.Payload, said.ID)
		}
		if _, recorded := testserver.EventOfType(t, r.feed, "feed", "step.recorded"); !bytes.Contains(recorded.Payload, []byte(run)) {
			t.Errorf("%s got the step %s, want %s", r.login, recorded.Payload, run)
		}
		testserver.RequireBoardTitles(t, "the open board's delta", r.board.Delta(t, "board").Set["columns"], map[string]string{"HUB-4": title})

		testserver.SubscribeEvents(t, r.later, "since", &r.opened)
		if _, replayed := testserver.EventOfType(t, r.later, "since", "issue.updated"); replayed.ID != changed.ID {
			t.Errorf("the events since %d replay the change %d to %s, want %d", r.opened, replayed.ID, r.login, changed.ID)
		}
		r.next.Send(t, testserver.DeliverySubscribe("other", testserver.LegionView("OTHER")))
		r.next.Snapshot(t, "other")
		r.next.Send(t, testserver.DeliverySubscribe("issue", core.DeliveryLiveView{Kind: core.LegionIssueViewForTest, Issue: apitest.IssueMember("HUB-4")}))
		r.next.Snapshot(t, "issue")
	}
}

func placesOf(pool *store.Pool) map[string]connwait.PlaceCounts {
	places := map[string]connwait.PlaceCounts{}
	for _, stats := range pool.Stats() {
		if stats.Places != nil {
			places[stats.Name] = *stats.Places
		}
	}
	return places
}

// TestAnOpenPageTakesNoPlaceOfARequest has requests take every place at both pools that requests use, so no new one is let in.
// The pages that were open before read on and take no place, and neither does a page whose upgrade needed no connection of its
// own. A page that connects takes a place as any new request does, and has given it back once it is open: when 150 pages have
// connected at once, and all of them are open, no place is taken.
func TestAnOpenPageTakesNoPlaceOfARequest(t *testing.T) {
	t.Parallel()
	const full, limited, build, reconnecting = "alice", "bob@example.com", "/assets/index-AbCd1234.js", 150
	database := storetest.Open(t)
	elsewhere, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database})
	apitest.SeedLegionBoards(t, elsewhere, database, time.Now().UTC(), "HUB", "OTHER")
	for _, project := range []string{"HUB", "OTHER"} {
		testserver.SeedMember(t, database, deps, limited, "restricted", project)
	}
	notices := apitest.NewNoticeHub(database)
	served := storetest.WithConnectionWaits(t, database, connwait.Bounds{First: 300 * time.Millisecond, Later: 10 * time.Second})
	var requests *store.Store
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{
		Store: served, Notices: notices.Hub, Clock: clock.Real(),
		Register: func(mux api.RouteMux, lifetime context.Context, deps core.Deps) *api.ServerForTest {
			requests = storetest.RequestAsReleased(t, served)
			deps.Requests = requests
			return apptest.RegisterModules(mux, lifetime, deps)
		},
	}, nil)
	notices.Run(t)
	open := func(login string) *testserver.SocketClient {
		page := rig.DialBuild(t, "dev", apitest.AsUser(login)).ServedBy(database)
		page.Send(t, testserver.DeliverySubscribe("board", testserver.LegionView("HUB")))
		page.Snapshot(t, "board")
		return page
	}
	pages := []*testserver.SocketClient{open(full), open(limited)}

	releases := []func(){holdAsRequests(t, served.Pool), holdAsRequests(t, requests.Pool)}
	taken := placesOf(served.Pool)
	if _, counted := taken["live"]; counted || len(taken) < len(releases) {
		t.Errorf("places are counted at the pools %v, want the two of requests and never the live pages'", taken)
	}
	refused := httptest.NewRecorder()
	rig.Handler.ServeHTTP(refused, apitest.NewDispatchRequest(t, http.MethodGet, "/api/v2/issues/HUB-4", nil, full).WithContext(testwait.Context(t)))
	apitest.RequireTryAgain(t, "control: a new request", refused.Result(), apicode.Overloaded)
	if status := rig.RefusedBuild(t, build, apitest.AsUser(full)); status != apicode.Overloaded.Status() {
		t.Errorf("control: the upgrade that needs a connection answered %d, want %d", status, apicode.Overloaded.Status())
	}
	asRequest(testwait.Context(t), func(ctx context.Context) {
		if _, err := served.Pool.Exec(store.OnLivePool(ctx), `select 1`); err != nil {
			t.Errorf("a read for a page whose request has had no connection: %v", err)
		}
	})
	const title = "Changed while requests have every place"
	apitest.ChangeIssue(t, elsewhere, "HUB-4", map[string]any{"title": title}, full)
	for nth, page := range pages {
		testserver.RequireBoardTitles(t, fmt.Sprintf("the delta of page %d", nth), page.Delta(t, "board").Set["columns"], map[string]string{"HUB-4": title})
		page.Send(t, testserver.DeliverySubscribe("other", testserver.LegionView("OTHER")))
		page.Snapshot(t, "other")
	}
	if now := placesOf(served.Pool); !maps.Equal(now, taken) {
		t.Errorf("after the pages' reads the places are %v, want those before, %v", now, taken)
	}
	for _, release := range releases {
		release()
	}

	var dials sync.WaitGroup
	for range reconnecting {
		dials.Go(func() {
			for testwait.Context(t).Err() == nil {
				conn, answer, err := apitest.DialLive(t, gws.DefaultDialer, testserver.LiveSocketOfBuild(rig, build), apitest.AsUser(full))
				if err == nil {
					testcleanup.Add(t, func() { _ = conn.Close() })
					return
				}
				if answer == nil || answer.StatusCode != apicode.Overloaded.Status() {
					t.Errorf("connect again: %v (%v)", err, answer)
					return
				}
			}
		})
	}
	dials.Wait()
	rig.Sockets(t, len(pages)+reconnecting)
	requirePlaces(t, fmt.Sprintf("with %d pages open", len(pages)+reconnecting), served.Pool, 0)
}
