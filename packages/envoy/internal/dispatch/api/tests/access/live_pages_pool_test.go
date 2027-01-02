//go:build testhooks

package access_test

import (
	"bytes"
	"context"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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
