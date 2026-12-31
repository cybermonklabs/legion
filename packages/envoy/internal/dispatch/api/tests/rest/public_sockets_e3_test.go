//go:build testhooks

package rest_test

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	apiMoveAccess "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAnAccessChangeLosesNoPublicFrame(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	apitest.SeedPeople(t, database, "bob@example.com")
	gate := storetest.NewStatementGate()
	database = apitest.TracePublicSocketStore(t, database, gate)
	notices := apitest.NewNoticeHub(database)
	held := &testserver.HeldWrites{}
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{
		Store: database, Notices: notices.Hub, LiveSocketPingClock: clocktest.Held(), LiveSocketClock: clocktest.Held(),
	}, held.Listen)
	delivered := make(chan struct{}, 1)
	notices.Hub.Handle(store.AccessChangedChannel, func(string) { apitest.SignalOnce(delivered) })
	notices.Run(t)
	issue := testserver.CreatePlainIssue(t, rig.Handler, "OPEN")
	client := rig.DialBuild(t, "dev", apitest.AsUser("bob@example.com"))
	testserver.SubscribeEvents(t, client, "events", nil)
	socket := rig.Sockets(t, 1)[0]
	held.Hold(t)
	last := apitest.SeedEvents(t, database, issue, 4, 0)
	apitest.WaitUntil(t, "three event frames queued behind one write", func() bool {
		return held.Waiting.Load() > 0 && len((*core.LiveSocketStreamForTest(socket))) == 3
	})
	reread := make(chan model.Actor, 1)
	gate.Arm(func(query pgx.TraceQueryStartData) bool {
		if !strings.HasPrefix(query.SQL, core.EventSelectForTest) || len(query.Args) != 4 || !strings.Contains(query.SQL, "c.id = $2") {
			return false
		}
		after, afterOK := query.Args[0].(int64)
		through, throughOK := query.Args[1].(int64)
		return afterOK && throughOK && after == last-3 && through >= last
	}, func(ctx context.Context, _ *pgx.Conn) {
		reader, _ := model.SocketReader(ctx)
		reread <- reader
	})
	apitest.AccessWrite(t, database, "list a reader on a project that stays public", func(tx pgx.Tx) error {
		_, _, err := access.AddPrincipal(t.Context(), tx, api.ServerDepsForTest(rig.Served).Events, "OPEN", access.PrincipalPerson, "bob@example.com", model.Actor{Kind: "user", ID: "alice@example.com"})
		return err
	})
	testwait.Receive(t, "the public list change to reach the server", delivered)
	end := apitest.EventHead(t, database)
	if end != last+1 {
		t.Fatalf("access write ended at event %d, want %d after the four seeded events", end, last+1)
	}
	held.Release()
	end = apitest.SeedEvents(t, database, issue, 1, 0)
	for id := last - 3; id <= end; id++ {
		if got := testserver.NextEventID(t, client, "events"); got != id {
			t.Fatalf("public feed across the change: got event %d, want %d", got, id)
		}
	}
	select {
	case reader := <-reread:
		if reader.ID != "bob@example.com" || reader.Viewer == nil || reader.Viewer.Person != reader.ID {
			t.Errorf("the reread used %q without Bob's viewer, want the socket's authenticated reader", reader.ID)
		}
	default:
		t.Error("the writer sent the queued frames without reading them again from the last written event")
	}
}

func TestPublicAccessChangeRepairsAnAlreadyBoundedReplay(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	notices := apitest.NewNoticeHub(database)
	held := &testserver.HeldWrites{}
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{
		Store: database, Notices: notices.Hub, LiveSocketPingClock: clocktest.Held(), LiveSocketClock: clocktest.Held(),
	}, held.Listen)
	delivered := make(chan struct{}, 1)
	notices.Hub.Handle(store.AccessChangedChannel, func(string) { apitest.SignalOnce(delivered) })
	notices.Run(t)
	issue := testserver.CreatePlainIssue(t, rig.Handler, "OPEN")
	since := apitest.EventHead(t, database)
	apitest.SeedEvents(t, database, issue, apiMoveAccess.MaxLiveReplayForTest, 0)
	client := rig.DialBuild(t, "dev", apitest.AsUser("bob"))
	socket := rig.Sockets(t, 1)[0]
	held.Hold(t)
	testserver.SendEventsSubscribe(t, client, "events", &since)
	held.WaitHeld(t, socket)
	tail := apitest.SeedEvents(t, database, issue, 2, 0)
	relay := (*api.ServerEventRelayForTest(rig.Served))
	apitest.WaitUntil(t, "the two live events after the full replay to reach the relay", func() bool {
		state := relay.StateForTest()
		return state.Running && state.Published >= tail
	})
	apitest.NotifyChannel(t, database, store.AccessChangedChannel, "")
	testwait.Receive(t, "the access notice while the full replay is held", delivered)
	held.Release()

	if start := testserver.EventsStart(t, client, "events"); !start.ReplayComplete {
		t.Fatalf("replay of exactly %d events is incomplete", apiMoveAccess.MaxLiveReplayForTest)
	}
	for id := since + 1; id <= tail; id++ {
		if got := testserver.NextEventID(t, client, "events"); got != id {
			t.Fatalf("public event after the access notice = %d, want %d", got, id)
		}
	}
}

// A reset after the cursor check must end the subscription as behind, not
// replay rows whose IDs happen to overlap the old log.
func TestSocketReplayRefusesResetBetweenChecks(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	gate := &socketReplayResetGate{at: make(chan string, 1), resume: make(chan struct{})}
	release := sync.OnceFunc(func() { close(gate.resume) })
	defer release()
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{
		Store: apitest.TracePublicSocketStore(t, database, gate), LiveSocketPingClock: clocktest.Held(), LiveSocketClock: clocktest.Held(),
	}, nil)
	issue := testserver.CreatePlainIssue(t, rig.Handler, "OPEN")
	const head = 100
	if got := apitest.SeedEvents(t, database, issue, head-int(apitest.EventHead(t, database)), 0); got != head {
		t.Fatalf("initial event log head = %d, want %d", got, head)
	}
	relay := (*api.ServerEventRelayForTest(rig.Served))
	relay.AroundReadForTest(func() func() {
		<-t.Context().Done()
		return nil
	})
	_, _, published := testserver.SubscribeRelay(t, relay)
	if published != head {
		t.Fatalf("relay cursor = %d, want %d", published, head)
	}
	client := rig.DialBuild(t, "dev", apitest.AsUser("bob"))
	rig.Sockets(t, 1)
	api.ServerSocketAccessForTest(rig.Served).Invalidate()
	gate.armed.Store(true)
	since := int64(90)
	testserver.SendEventsSubscribe(t, client, "events", &since)
	point := testwait.Receive(t, "the replay to pass its cursor check and reach the reset gate", gate.at)

	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin reset: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(t.Context(), `truncate events restart identity cascade`); err != nil {
		t.Fatalf("reset event log: %v", err)
	}
	if _, err := tx.Exec(t.Context(), `
		insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select $1, value, 'replacement', '{"kind":"session","id":"seed"}'::jsonb, '{}'::jsonb, false, now() - interval '1 hour'
		from generate_series(1, 95) as value
	`, issue); err != nil {
		t.Fatalf("refill event log: %v", err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatalf("commit reset and refill: %v", err)
	}
	release()
	switch frame := testserver.EventFeedFrame(t, client, "the replay decision after the event log reset").(type) {
	case apiMoveAccess.LiveEnded:
		if frame.Sub != "events" || frame.Reason != apiMoveAccess.LiveEndedBehindForTest {
			t.Fatalf("reset at %s ended with %+v, want events behind", point, frame)
		}
	case apiMoveAccess.LiveEventsStart:
		var ids []int64
		for range 5 {
			ids = append(ids, testserver.NextEventID(t, client, "events"))
		}
		t.Fatalf("reset at %s replayed replacement log IDs %v (replay_complete=%v), want behind", point, ids, frame.ReplayComplete)
	default:
		t.Fatalf("reset at %s sent %+v, want events behind", point, frame)
	}
}

type socketReplayResetGate struct {
	armed, checkedCursor, used atomic.Bool
	at                         chan string
	resume                     chan struct{}
}

func (gate *socketReplayResetGate) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !gate.armed.Load() {
		return ctx
	}
	if strings.Contains(data.SQL, "case when $2::bigint is null") {
		gate.checkedCursor.Store(true)
	}
	if !gate.checkedCursor.Load() {
		return ctx
	}
	var point string
	switch {
	case data.SQL == access.VisibleProjectsSQL:
		point = "viewer resolution"
	case strings.HasPrefix(data.SQL, core.EventSelectForTest):
		point = "replay query"
	}
	if point != "" && gate.used.CompareAndSwap(false, true) {
		gate.at <- point
		select {
		case <-gate.resume:
		case <-ctx.Done():
		}
	}
	return ctx
}

func (*socketReplayResetGate) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}
