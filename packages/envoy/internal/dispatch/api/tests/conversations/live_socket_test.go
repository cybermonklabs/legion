//go:build testhooks

package conversations_test

import (
	"bytes"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/testwait"
)

func hubConnCount(hub *core.DeliveryHubForTest) int {
	core.DeliveryHubMuForTest(hub).Lock()
	defer core.DeliveryHubMuForTest(hub).Unlock()
	if core.DeliveryHubGenerationForTest(hub) == nil {
		return 0
	}
	return len(core.HubGenerationConnsForTest(core.DeliveryHubGenerationForTest(hub)))
}

type servedCloseFrames struct {
	mu    sync.Mutex
	conns []*closeFrameConn
}

func (frames *servedCloseFrames) Listen(listener net.Listener) net.Listener {
	return closeFrameListener{Listener: listener, frames: frames}
}

func (frames *servedCloseFrames) wroteCloseFrame(n int) bool {
	frames.mu.Lock()
	defer frames.mu.Unlock()
	return n < len(frames.conns) && frames.conns[n].closeFrame
}

type closeFrameListener struct {
	net.Listener
	frames *servedCloseFrames
}

func (l closeFrameListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return conn, err
	}
	recorded := &closeFrameConn{Conn: conn, frames: l.frames}
	l.frames.mu.Lock()
	l.frames.conns = append(l.frames.conns, recorded)
	l.frames.mu.Unlock()
	return recorded, nil
}

type closeFrameConn struct {
	net.Conn
	frames     *servedCloseFrames
	closeFrame bool
}

// Write records the server's close frame as it starts to write it. gorilla writes a control frame
// in one Write, its first byte the FIN bit and the opcode; no data frame's write starts with that
// byte, and a JSON payload written on its own starts with '{'.
func (c *closeFrameConn) Write(p []byte) (int, error) {
	if len(p) > 0 && p[0] == 0x80|gws.CloseMessage {
		c.frames.mu.Lock()
		c.closeFrame = true
		c.frames.mu.Unlock()
	}
	return c.Conn.Write(p)
}

// A delivery subscribe answers a fresh read's snapshot, and a merge after it reaches the page as
// a delta that lands on a fresh read's body, even when the initial event feed arrives after the
// merge's change mark. passQuiet settles that feed and every mark before the one clock move, so no
// feed mark can postpone the recompute past it. The hub shares the server's fake through
// fakeHubClock, whose arm and move take the same lock, so the move cannot split a timer's read and arm.
func TestTheDeliverySocketAnswersASubscribeWithASnapshot(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	fake := clocktest.New(now)
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{Clock: fake}, nil)
	hub := rig.HubOnClock(fake)
	apitest.SeedHubSettings(t, rig.Database)
	apitest.UpsertPR(t, rig.Database, apitest.HubPR(1, now.Add(-3*time.Hour)))
	release := apitest.HoldEventWrite(t, rig.Database)
	testserver.CreateHubIssue(t, rig.Handler, map[string]any{"title": "Ship widgets"})

	client := rig.DialBuild(t, "dev", apitest.AsUser("alice"))
	client.Send(t, testserver.DeliverySubscribe("t", testserver.TimelineRange(now.Add(-48*time.Hour), now, "")))
	snapshot := client.Snapshot(t, "t")
	apitest.RequireSameBody(t, "the socket's snapshot", snapshot.Body, testserver.FreshViewBody(t, rig.Handler, rig.Database, core.DeliveryLiveTimelineForTest, snapshot.Body, ""))
	if _, ok := snapshot.Revs.Items["prs"]["acme/widgets#1"]; !ok {
		t.Fatalf("the snapshot's revisions %v hold no revision of acme/widgets#1", snapshot.Revs.Items)
	}

	apitest.UpsertPR(t, rig.Database, apitest.HubPR(2, now.Add(-2*time.Hour)))
	head, err := delivery.ChangesHead(t.Context(), rig.Database.Pool)
	if err != nil {
		t.Fatalf("read the newest delivery change after the merge: %v", err)
	}
	hub.WaitChangeCursor(t, head.Seq)
	if hub.Count(0, testserver.NoteIs("events seeded")) != 0 {
		t.Fatal("the initial event feed was seeded while the event write was held. The hold did not outlast the merge's change mark")
	}
	release()
	hub.PassQuiet(t)
	delta := client.Delta(t, "t")
	if got := testserver.LiveUpsertIDs(t, delta, "prs"); !slices.Equal(got, []string{"acme/widgets#2"}) {
		t.Fatalf("the merge's delta upserts %v, want acme/widgets#2", got)
	}
	testserver.RequireLandsOnRead(t, rig.Handler, rig.Database, core.DeliveryLiveTimelineForTest, snapshot.Body, delta, "")
}

func TestAnUnauthenticatedUpgradeIsRefused(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{}, nil)
	for name, header := range map[string]http.Header{
		"no credential":     nil,
		"an unknown bearer": apitest.WithBearer("not-a-token"),
	} {
		if status := rig.Refused(t, header); status != http.StatusUnauthorized {
			t.Errorf("%s: the upgrade answered %d, want 401", name, status)
		}
	}
	if open := core.LiveSocketSetAllForTest(api.ServerLiveSocketsForTest(rig.Served)); len(open) != 0 {
		t.Fatalf("%d sockets open after refused upgrades", len(open))
	}
}

func TestAForeignOriginIsRefused(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{}, nil)
	foreign := apitest.AsUser("alice")
	foreign.Set("Origin", "https://other.example")
	if status := rig.RefusedBuild(t, "dev", foreign); status != http.StatusForbidden {
		t.Fatalf("another site's page opening the socket with alice's credential was answered %d, want 403", status)
	}

	own := apitest.AsUser("alice")
	own.Set("Origin", "http://"+rig.Host)
	client := rig.DialBuild(t, "dev", own)
	client.Send(t, api.LiveUnsubscribe{Type: "unsubscribe"})
	client.Refusal(t, "", "INVALID_FRAME")
}

func TestABearerMayReadTheSocket(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{}, nil)
	apitest.SeedHubSettings(t, rig.Database)
	minted := apitest.MintAgentToken(t, rig.Handler)
	for name, token := range map[string]string{"the shared token": "agent-token", "a personal token": minted.Token} {
		t.Run(name, func(t *testing.T) {
			client := rig.Dial(t, apitest.WithBearer(token))
			client.Send(t, testserver.DeliverySubscribe("p", testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, "")))
			client.Snapshot(t, "p")
		})
	}
}

// A bearer revoked while its socket is open loses the socket at the next check's resolution, as
// the document socket does: the request's context ends, and the socket closes with 1008. The
// resolutions run on the server's clock (whileCallerResolves), a fake the row moves to each one
// once the socket has armed it, so a resolution comes when the row moves there and at no other
// moment. The socket's read deadline runs on a fake no one moves (liveSocketClock), so no pong the
// runner holds back ends the socket before the revocation. The revoke runs on the socket's own
// server, which drops the token's entry from its identity cache once the revoke commits
// (revokeAgentTokenOf), so the check after it reads the revoked row.
func TestARevokedBearerClosesItsSocketWithPolicyViolation(t *testing.T) {
	t.Parallel()
	resolutions := clocktest.New(time.Now())
	opened := resolutions.Now()
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{Clock: resolutions, LiveSocketClock: clocktest.Held()}, nil)
	check := api.ServerDepsForTest(rig.Served).CredentialCheck
	minted := apitest.MintAgentToken(t, rig.Handler)
	client := rig.Dial(t, apitest.WithBearer(minted.Token))

	next := apitest.DriveHeartbeats(t, resolutions, opened.Add(check), 3, check, 1)
	client.SentNothingUnread(t, "the idle socket of a token that resolves")
	if response := apitest.DispatchRequest(t, rig.Handler, http.MethodDelete, "/api/v1/me/agent-tokens/"+minted.ID, nil, "alice"); response.Code != http.StatusNoContent {
		t.Fatalf("revoke the token: status=%d body=%s", response.Code, response.Body.String())
	}
	resolutions.Set(next)
	if code, _ := client.CloseCode(t); code != gws.ClosePolicyViolation {
		t.Fatalf("the revoked token's socket closed with %d, want 1008", code)
	}
	rig.Sockets(t, 0)
}

// A page of a newer build may send members this build does not declare while a release rolls
// out: a subscribe frame carrying them is answered with its snapshot. A frame type or a view kind
// this build cannot serve is still refused, so the page reconnects to another process.
func TestASubscribeWithAMemberNoFrameDeclaresIsAnswered(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{}, nil)
	apitest.SeedHubSettings(t, rig.Database)
	client := rig.DialBuild(t, "dev", apitest.AsUser("alice"))

	client.SendText(t, []byte(`{"type":"subscribe","sub":"p","since":1,"view":{"kind":"timeline","window":{"preset":7,"anchor":"end"},"query":"","density":"compact"}}`))
	client.Snapshot(t, "p")

	client.SendText(t, []byte(`{"type":"resubscribe","sub":"q"}`))
	client.Refusal(t, "q", "INVALID_FRAME")
	client.SendText(t, []byte(`{"type":"subscribe","sub":"r","view":{"kind":"forecast"}}`))
	client.Refusal(t, "r", "INVALID_FRAME")
}

func TestAMalformedFrameIsAnErrorFrameNotAClose(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{}, nil)
	client := rig.DialBuild(t, "dev", apitest.AsUser("alice"))
	for _, test := range []struct {
		name   string
		frame  string
		binary bool
		sub    string
		code   string
		names  string
	}{
		{name: "a subscribe without a view", frame: `{"type":"subscribe","sub":"a"}`, sub: "a", code: "INVALID_FRAME"},
		{name: "a subscribe without a sub", frame: `{"type":"subscribe"}`, code: "INVALID_FRAME"},
		{name: "a view of no kind Dispatch serves", frame: `{"type":"subscribe","sub":"b","view":{"kind":"forecast"},"since":1}`, sub: "b", code: "INVALID_FRAME"},
		{name: "an unknown type", frame: `{"type":"resubscribe","sub":"c"}`, sub: "c", code: "INVALID_FRAME"},
		{name: "an unsubscribe without a sub", frame: `{"type":"unsubscribe"}`, code: "INVALID_FRAME"},
		{name: "text that is not JSON", frame: `subscribe`, code: "INVALID_FRAME"},
		{name: "two JSON values", frame: `{"type":"unsubscribe","sub":"d"} {}`, code: "INVALID_FRAME"},
		{name: "a binary message", frame: `{"type":"unsubscribe","sub":"e"}`, binary: true, code: "INVALID_FRAME"},
		{name: "a NUL in the sub", frame: `{"type":"unsubscribe","sub":"f\u0000"}`, code: "NUL_CHARACTER", names: "sub "},
		{name: "a NUL in the query", frame: `{"type":"subscribe","sub":"g","view":{"kind":"timeline","window":{"preset":7},"query":"repo=a%00b"}}`, sub: "g", code: "NUL_CHARACTER", names: "query parameter repo "},
	} {
		kind := gws.TextMessage
		if test.binary {
			kind = gws.BinaryMessage
		}
		if err := client.Conn.WriteMessage(kind, []byte(test.frame)); err != nil {
			t.Fatalf("%s: send: %v", test.name, err)
		}
		refusal := client.Refusal(t, test.sub, test.code)
		if !strings.HasPrefix(refusal.Message, test.names) || strings.ContainsRune(refusal.Message, 0) {
			t.Fatalf("%s: refusal %q, want one naming %q with no NUL in it", test.name, refusal.Message, test.names)
		}
	}

	client.Send(t, testserver.DeliverySubscribe("h", testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, "")))
	client.Refusal(t, "h", "DELIVERY_NOT_CONFIGURED")
}

func readLimitDeadlines() (deadlines *clocktest.Fake, drain time.Time) {
	start := time.Date(2026, time.November, 1, 0, 0, 0, 0, time.UTC)
	return clocktest.New(start), start.Add(core.LiveSocketCloseWaitForTest)
}

func readLimitDrained(t *testing.T, rig *testserver.LiveSocketRig, deadlines *clocktest.Fake, drain time.Time) {
	t.Helper()
	deadlines.AwaitArmedAt(t, "the deadline of the drain of the rest of the frame past the read limit", drain)
	deadlines.Set(drain)
	rig.Sockets(t, 0)
}

func TestAFrameOverTheReadLimitClosesTheSocket(t *testing.T) {
	t.Parallel()
	deadlines, drain := readLimitDeadlines()
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{LiveSocketClock: deadlines}, nil)
	dialer := *gws.DefaultDialer
	dialer.WriteBufferSize = 10 << 20
	client := rig.OpenBuild(t, &dialer, "dev", apitest.AsUser("alice")).Read()

	revisions := strings.Repeat("0", 7<<20)
	subscribe := []byte(`{"type":"subscribe","sub":"r","view":{"kind":"bogus"},"resume":{"seq":"0","revs":{"items":{},"maps":{},"counts":{},"fields":{"f":"` + revisions + `"}}}}`)
	written := make(chan error, 1)
	go func() { written <- client.Conn.WriteMessage(gws.TextMessage, subscribe) }()
	if err := testwait.Receive(t, "the write of the 7 MiB subscribe frame", written); err != nil {
		t.Fatalf("write the 7 MiB subscribe frame: %v", err)
	}
	client.Refusal(t, "r", "INVALID_FRAME")

	oversized := []byte(`{"type":"unsubscribe","sub":"` + strings.Repeat("a", 9<<20) + `"}`)
	go func() { _ = client.Conn.WriteMessage(gws.TextMessage, oversized) }()
	if code, _ := client.CloseCode(t); code != gws.CloseMessageTooBig {
		t.Fatalf("a 9 MiB frame closed the socket with %d, want 1009", code)
	}
	readLimitDrained(t, rig, deadlines, drain)
}

// Chrome on desktop sends a message over 64 KiB in frames of at most 131,000 bytes, the capacity of
// the data pipe its renderer fills for the network service (services/network/websocket.cc). The read
// limit counts a message's frames together: the frame that takes the message past 8 MiB closes the
// socket with 1009, though the message never finishes.
func TestAMessageOverTheReadLimitInChromesFramesClosesTheSocket(t *testing.T) {
	t.Parallel()
	deadlines, drain := readLimitDeadlines()
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{LiveSocketClock: deadlines}, nil)
	const frame = 131000
	dialer := *gws.DefaultDialer
	dialer.WriteBufferSize = frame
	client := rig.OpenBuild(t, &dialer, "dev", apitest.AsUser("alice")).Read()

	writer, err := client.Conn.NextWriter(gws.TextMessage)
	if err != nil {
		t.Fatalf("open a message: %v", err)
	}
	go func() { _, _ = writer.Write(bytes.Repeat([]byte("a"), 65*frame+1)) }()
	if code, _ := client.CloseCode(t); code != gws.CloseMessageTooBig {
		t.Fatalf("65 frames of 131,000 bytes closed the socket with %d, want 1009", code)
	}
	readLimitDrained(t, rig, deadlines, drain)
}

func TestAWindowWiderThanTheMaximumIsAnErrorFrame(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{}, nil)
	apitest.SeedHubSettings(t, rig.Database)
	client := rig.DialBuild(t, "dev", apitest.AsUser("alice"))
	to := time.Now().UTC().Truncate(time.Second)

	client.Send(t, testserver.DeliverySubscribe("wide", testserver.TimelineRange(to.Add(-core.MaxDeliveryWindowForTest-time.Second), to, "")))
	if refusal := client.Refusal(t, "wide", "INVALID_QUERY"); refusal.Message != "from..to must not span more than 84 days" {
		t.Fatalf("refusal %q, want the GET route's", refusal.Message)
	}

	client.Send(t, testserver.DeliverySubscribe("widest", testserver.TimelineRange(to.Add(-core.MaxDeliveryWindowForTest), to, "")))
	client.Snapshot(t, "widest")
}

// The page stops reading, so the server's writer waits in a write on the connection, its queue
// fills, and the next frame overflows it. The writer is held at the gate of heldWrites, as a page
// that reads nothing holds it, rather than by TCP backpressure on shrunken buffers, whose
// wall-clock write deadline this row cannot keep: with
// that deadline dropped instead, one run in about nine stopped with the page's own frames no
// longer reaching the server, so the queue never overflowed. ss showed it on such a run: the page's
// side held 1.2 MB unsent and retransmitted with its timer backed off nine times, while the server
// had received 101 KB and the page knew of 29 KB acknowledged. Two
// product timers would end the held socket on the wall clock before the page reads again on a
// loaded machine, neither of which is this row's subject: the pong deadline, two default
// heartbeats after the open, which runs on a fake no one moves here (liveSocketClock), and the
// write deadline the writer sets on the connection (liveSocketWriteWait), which heldConn moves on
// by the time the write waited at the gate. The heartbeat's ping runs on a fake no one moves too
// (liveSocketPingClock), so no ping and heartbeat frame joins the frames the held writer sends,
// however long the run takes.
func TestASlowReaderIsClosedNotBuffered(t *testing.T) {
	t.Parallel()
	held := &testserver.HeldWrites{}
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{LiveSocketClock: clocktest.Held(), LiveSocketPingClock: clocktest.Held()}, held.Listen)
	client := rig.OpenBuild(t, gws.DefaultDialer, "dev", apitest.AsUser("alice"))
	socket := rig.Sockets(t, 1)[0]
	held.Hold(t)

	const sent = 300
	sub := strings.Repeat("s", 4096)
	for n := range sent {
		client.SendText(t, []byte(`{"type":"resubscribe","sub":"`+sub+strconv.Itoa(n)+`"}`))
	}
	apitest.WaitUntil(t, fmt.Sprintf("the socket's %d-frame queue to overflow", core.LiveSocketQueueForTest2), core.LiveSocketOverflowedFuncForTest(socket))

	held.Release()
	code, messages := client.Read().CloseCode(t)
	if code != gws.CloseTryAgainLater {
		t.Fatalf("the slow page's socket closed with %d, want 1013", code)
	}
	if messages >= sent {
		t.Fatalf("the slow page was sent %d of %d answers: the socket buffered them", messages, sent)
	}
	rig.Sockets(t, 0)
}

func TestShutdownClosesEverySocketWithServiceRestart(t *testing.T) {
	t.Parallel()
	events := testserver.NewFakeLiveKind(0, 0)
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{LiveKinds: map[string]core.LiveKindForTest{api.LiveEventsViewForTest: events.Kind(true)}}, nil)
	apitest.SeedHubSettings(t, rig.Database)
	person := rig.DialBuild(t, "dev", apitest.AsUser("alice"))
	agent := rig.Dial(t, apitest.WithBearer("agent-token"))
	person.Send(t, testserver.DeliverySubscribe("t", testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, "")))
	person.Snapshot(t, "t")
	agent.Send(t, testserver.LiveSubscribe("e", testserver.EventsView(), ""))
	running := events.Next(t, "the agent's events subscription")

	rig.Stop()
	for name, client := range map[string]*testserver.SocketClient{"the person's": person, "the agent's": agent} {
		if code, _ := client.CloseCode(t); code != gws.CloseServiceRestart {
			t.Errorf("%s socket closed with %d, want 1012", name, code)
		}
	}
	testwait.Returns(t, "every live socket's handler, and the subscriptions it ran, to return once the server stopped", core.LiveSocketSetWaitFuncForTest(api.ServerLiveSocketsForTest(rig.Served)))
	testwait.Returns(t, "the delivery hub's generation to return once the server stopped", core.DeliveryHubWaitFuncForTest(api.ServerDeliveryHubForTest(rig.Served)))
	if held := hubConnCount(api.ServerDeliveryHubForTest(rig.Served)); held != 0 {
		t.Fatalf("the hub holds subscriptions of %d closed sockets", held)
	}
	select {
	case <-running.Done:
	default:
		t.Fatal("the socket's wait returned with its events subscription still running")
	}
	if stops := running.Stops.Load(); stops != 1 {
		t.Fatalf("the events subscription was stopped %d times, want once", stops)
	}
}

// A socket lives its age on the server's clock (serveLiveSocket), a fake the row moves: short of
// the age the socket still serves, and once the clock reaches it the socket closes with 4001 "max
// age", which a page answers by reopening at once.
func TestASocketPastItsAgeClosesWithMaxAge(t *testing.T) {
	t.Parallel()
	const age = contracts.LiveSocketMinAge
	serverClock := clocktest.New(time.Now())
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{Clock: serverClock, LiveSocketAge: func() time.Duration { return age }}, nil)
	expiry := serverClock.Now().Add(age)
	client := rig.DialBuild(t, "dev", apitest.AsUser("alice"))
	serverClock.AwaitArmedAt(t, "the socket's age, armed as it opened", expiry)
	sendMarker(t, client)
	if !client.Open() {
		t.Fatalf("the socket closed with the server's clock short of its age: %v", client.Err)
	}
	rig.Sockets(t, 1)
	serverClock.Set(expiry)
	closed := client.CloseError(t)
	if closed.Code != contracts.LiveSocketMaxAgeClose || closed.Text != "max age" {
		t.Fatalf("the socket past its age closed with %d %q, want %d \"max age\", which a page answers by reopening at once", closed.Code, closed.Text, contracts.LiveSocketMaxAgeClose)
	}
	rig.Sockets(t, 0)
}

func TestQueuedGitHubHeadNoticeClosesSocketAfterAccessChanges(t *testing.T) {
	t.Parallel()
	held := &testserver.HeldWrites{}
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{
		Relay: true, Clock: clocktest.Held(),
		LiveSocketClock: clocktest.Held(), LiveSocketPingClock: clocktest.Held(),
	}, held.Listen)
	testserver.CreatePlainIssue(t, rig.Handler, "OPEN")
	client := rig.DialBuild(t, "dev", apitest.AsUser("alice")).ServedBy(rig.Database)
	testserver.SubscribeEvents(t, client, "feed", nil)
	socket := rig.Sockets(t, 1)[0]
	held.Hold(t)

	epoch := api.ServerSocketAccessForTest(rig.Served).Epoch()
	first := api.LiveGitHubHeadChanged{
		Type: "github_head_changed", Repo: "acme/widgets", Number: 7, Head: strings.Repeat("a", 40),
	}
	second := first
	second.Number++
	notices := api.ServerGitHubHeadNoticesForTest(rig.Served)
	api.SendGitHubHeadsForTest(notices, epoch, []string{"OPEN"}, first, second)
	apitest.WaitUntil(t, "the first notice in the writer and the second in its queue", func() bool {
		return held.Waiting.Load() > 0 && len(*core.LiveSocketStreamForTest(socket)) == 1
	})
	api.ServerSocketAccessForTest(rig.Served).Invalidate()
	held.Release()

	first.Sub = "feed"
	if frame := testserver.EventFeedFrame(t, client, "the notice the writer already started"); frame != first {
		t.Fatalf("got %+v, want the first notice %+v", frame, first)
	}
	if code, extra := client.CloseCode(t); code != contracts.LiveSocketMaxAgeClose || extra != 0 {
		t.Fatalf("got close code %d and %d more frames, want reopenable close %d and no queued notice", code, extra, contracts.LiveSocketMaxAgeClose)
	}
}

func TestEachSocketsAgeFallsInItsWindow(t *testing.T) {
	t.Parallel()
	served := &api.ServerForTest{Server: &core.Server{}}
	drawn := map[time.Duration]struct{}{}
	for range 1000 {
		age := api.ServerLiveSocketAgeForTest(served)
		if age < contracts.LiveSocketMinAge || age >= contracts.LiveSocketMaxAge {
			t.Fatalf("a socket's age %s is outside [%s, %s)", age, contracts.LiveSocketMinAge, contracts.LiveSocketMaxAge)
		}
		drawn[age] = struct{}{}
	}
	if len(drawn) < 990 {
		t.Fatalf("1,000 sockets drew %d distinct ages, want them drawn at random", len(drawn))
	}
}

// An events subscription that keeps the stream queue full while its writer is held neither holds
// back the hub's frames nor overflows the hub's queue: the hub's queue fills beside it, and once
// the writer writes again every hub frame is written ahead of the stream frames still queued.
func TestHubFramesAreWrittenAheadOfAFullStreamQueue(t *testing.T) {
	t.Parallel()
	busy := testserver.NewFakeLiveKind(-1, 512)
	held := &testserver.HeldWrites{}
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{
		LiveSocketPingClock: clocktest.Held(), LiveSocketClock: clocktest.Held(),
		LiveKinds: map[string]core.LiveKindForTest{api.LiveEventsViewForTest: busy.Kind(true)},
	}, held.Listen)
	recomputes := observeHubRecomputes(api.ServerDeliveryHubForTest(rig.Served))
	client := rig.OpenBuild(t, gws.DefaultDialer, "dev", apitest.AsUser("alice"))
	held.Hold(t)
	client.Send(t, testserver.LiveSubscribe("busy", testserver.EventsView(), ""))
	busy.Next(t, "the busy events subscription")
	socket := rig.Sockets(t, 1)[0]
	held.WaitHeld(t, socket)

	const answers = 8
	subs := make([]string, answers)
	for n := range answers {
		subs[n] = "d" + strconv.Itoa(n)
		client.Send(t, testserver.DeliverySubscribe(subs[n], testserver.LivePipelineView(nil)))
	}
	recomputes.awaitQueued(t, "the hub answers every delivery view", socket, answers)
	if core.LiveSocketOverflowedForTest(socket) {
		t.Fatal("the hub's queue overflowed beside a full stream queue")
	}

	held.Release()
	client.Read()
	var first dispatchwire.LiveError
	for {
		frame := testserver.DecodeSocketFrame(t, client.Take(t, "the first hub frame"))
		if refusal, ok := frame.(dispatchwire.LiveError); ok {
			first = refusal
			break
		}
	}
	if first.Code != "DELIVERY_NOT_CONFIGURED" {
		t.Fatalf("the first hub frame = %+v, want DELIVERY_NOT_CONFIGURED", first)
	}
	rest := slices.DeleteFunc(slices.Clone(subs), func(sub string) bool { return sub == first.Sub })
	if len(rest) != answers-1 {
		t.Fatalf("the first hub frame refuses %q, not one of the delivery views %v", first.Sub, subs)
	}
	client.Refusals(t, "DELIVERY_NOT_CONFIGURED", rest...)
	client.Event(t, "busy")
	if !client.Open() {
		t.Fatalf("the socket ended: %v", client.Err)
	}
}

// A page that answers each ping keeps its socket, idle, across many heartbeats: each pong moves the
// socket's read deadline two heartbeats past it (serveLiveSocket's pongWait). The pings and the
// read deadline run on one fake of the row's own (liveSocketPingClock, liveSocketClock), which the
// row moves a heartbeat at a time, each time once a pong the page sent after the last move has
// moved the deadline two heartbeats past the clock and the writer has armed its next heartbeat,
// which it does once that heartbeat's ping and frame are written (clock.Ticker): four heartbeats
// on, the socket has been pinged at each, and has outlived the deadline its upgrade armed and the
// one after it, through its pongs alone. A page that answers no ping is the next test's.
func TestPingsKeepAnIdleSocketOpen(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, time.November, 1, 0, 0, 0, 0, time.UTC)
	heartbeats := clocktest.New(start)
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{LiveSocketClock: heartbeats, LiveSocketPingClock: heartbeats}, nil)
	heartbeat := core.DefaultStreamHeartbeatForTest
	answering := rig.OpenBuild(t, gws.DefaultDialer, "dev", apitest.AsUser("alice"))
	var pings atomic.Int32
	answering.Conn.SetPingHandler(func(data string) error {
		pings.Add(1)
		return answering.Conn.WriteControl(gws.PongMessage, []byte(data), time.Time{})
	})
	answering.Read()

	heartbeats.AwaitArmedAt(t, "the pong deadline the upgrade armed", start.Add(2*heartbeat))
	heartbeats.AwaitArmedAt(t, "the socket's first heartbeat", start.Add(heartbeat))
	for range 4 {
		heartbeats.Advance(heartbeat)
		heartbeats.AwaitArmedAt(t, "the pong deadline a pong after the move armed", heartbeats.Now().Add(2*heartbeat))
		heartbeats.AwaitArmedAt(t, "the heartbeat after the one the move brought", heartbeats.Now().Add(heartbeat))
	}
	if got := pings.Load(); got != 4 {
		t.Fatalf("the socket sent %d pings over four heartbeats of its clock, want one at each", got)
	}
	if !answering.Open() {
		t.Fatalf("an idle page that answers every ping lost its socket after %d pings: %v", pings.Load(), answering.Err)
	}
	rig.Sockets(t, 1)
}

// A page that answers no ping is closed once two heartbeats pass without a pong. It has gone or
// stopped reading, so the socket sends it no close frame: the connection ends, which a browser
// reports as 1006, and the page reconnects on its backoff, as after every close but 1012, which
// starts the backoff over (packages/dispatch/web/src/api/live-socket.ts, lost). 1008 would say its
// caller no longer resolves. The page reads that end as the end of the stream, which gorilla
// reports as a 1006 no frame carried, or as a reset, which gorilla reports with no code. So the row
// requires each page's read to end on the transport (docspeer.ReadEndedOnTransport), and reads
// whether the server began a close frame off its own writes (servedCloseFrames), which record a frame
// even where a reset after it can keep the frame from the page.
//
// The pings run on a fake of the row's own (liveSocketPingClock) and the read deadlines on another
// (liveSocketClock). The row moves the pings to the first heartbeat, at which every page is pinged
// and answers nothing, reads every socket still open with the read deadlines' clock short of the
// pong deadline each armed as it opened, two heartbeats on, and then moves that clock there.
func TestAPageThatAnswersNoPingLosesItsSocketWithNoCloseFrame(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, time.November, 1, 0, 0, 0, 0, time.UTC)
	pings, deadlines := clocktest.New(start), clocktest.New(start)
	frames := &servedCloseFrames{}
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{LiveSocketClock: deadlines, LiveSocketPingClock: pings}, frames.Listen)
	heartbeat := core.DefaultStreamHeartbeatForTest
	const silentPages = 8
	silent := make([]*testserver.SocketClient, silentPages)
	pinged := make([]atomic.Int32, silentPages)
	for i := range silent {
		silent[i] = rig.OpenBuild(t, gws.DefaultDialer, "dev", apitest.AsUser("bob"))
		silent[i].Conn.SetPingHandler(func(string) error {
			pinged[i].Add(1)
			return nil
		})
		silent[i].Read()
	}

	pongDeadline := start.Add(2 * heartbeat)
	deadlines.AwaitArmedCountAt(t, "every socket's pong deadline, armed as it opened", pongDeadline, silentPages)
	pings.AwaitArmedCountAt(t, "every socket's first heartbeat", start.Add(heartbeat), silentPages)
	pings.Set(start.Add(heartbeat))
	pings.AwaitArmedCountAt(t, "every socket's heartbeat after its unanswered ping", start.Add(2*heartbeat), silentPages)
	if open := core.LiveSocketSetAllForTest(api.ServerLiveSocketsForTest(rig.Served)); len(open) != silentPages {
		t.Errorf("%d sockets open on the server short of the pong deadline, want every silent page's %d", len(open), silentPages)
	}
	for i, page := range silent {
		if !page.Open() {
			t.Errorf("silent page %d's socket ended short of its pong deadline: %v", i, page.Err)
		}
	}

	deadlines.Set(pongDeadline)
	for i, page := range silent {
		testwait.Receive(t, fmt.Sprintf("the end of silent page %d's socket, which answers no ping, at its pong deadline", i), page.Ended)
		if !docspeer.ReadEndedOnTransport(page.Err) {
			t.Errorf("silent page %d's socket did not end in a transport disconnect: its last read: %v", i, page.Err)
		}
		if got := pinged[i].Load(); got != 1 {
			t.Errorf("silent page %d was pinged %d times before its socket ended, want the one heartbeat's ping", i, got)
		}
	}
	rig.Sockets(t, 0)
	for i := range silent {
		if frames.wroteCloseFrame(i) {
			t.Errorf("the server began to write a close frame on silent page %d's socket, want none: a page that answers no ping loses its socket with no close frame", i)
		}
	}
}

// An idle socket is sent a heartbeat frame beside each ping, since a browser shows the page no
// ping. The heartbeat runs on a fake of the row's own (liveSocketPingClock), which the row moves to
// the first heartbeat once the writer has armed it; the read deadline runs on a fake no one moves
// (liveSocketClock), so the socket waits for its first frame however long the machine takes.
func TestAnIdleDeliverySocketIsSentAHeartbeat(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, time.November, 1, 0, 0, 0, 0, time.UTC)
	pings := clocktest.New(start)
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{LiveSocketClock: clocktest.Held(), LiveSocketPingClock: pings}, nil)
	client := rig.DialBuild(t, "dev", apitest.AsUser("alice"))
	first := start.Add(core.DefaultStreamHeartbeatForTest)
	pings.AwaitArmedAt(t, "the socket's first heartbeat", first)
	pings.Set(first)
	if data := client.Take(t, "the heartbeat"); string(data) != `{"type":"heartbeat"}` {
		t.Fatalf("an idle socket's first frame = %s, want {\"type\":\"heartbeat\"} alone", data)
	}
}

func TestLiveHeartbeatReportsOnlyMatchingPongs(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, time.November, 1, 0, 0, 0, 0, time.UTC)
	pings := clocktest.New(start)
	deadlines := clocktest.New(start)
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{LiveSocketClock: deadlines, LiveSocketPingClock: pings}, nil)
	client := rig.OpenBuild(t, gws.DefaultDialer, "dev", apitest.AsUser("alice"))
	tags := make(chan string, 1)
	client.Conn.SetPingHandler(func(tag string) error {
		tags <- tag
		return nil
	})
	client.Read()
	interval := core.DefaultStreamHeartbeatForTest
	tick := func(at time.Time, want string) string {
		t.Helper()
		pings.AwaitArmedAt(t, "the next heartbeat", at)
		pings.Set(at)
		tag := testwait.Receive(t, "the socket's control ping", tags)
		if data := client.Take(t, "the heartbeat next to the ping"); string(data) != want {
			t.Fatalf("heartbeat = %s, want %s", data, want)
		}
		return tag
	}
	pong := func(tag string, elapsed time.Duration) {
		t.Helper()
		pings.Advance(elapsed)
		deadlines.Advance(time.Millisecond)
		if err := client.Conn.WriteControl(gws.PongMessage, []byte(tag), time.Time{}); err != nil {
			t.Fatal(err)
		}
		deadlines.AwaitArmedAt(t, "the pong renewed the read deadline", deadlines.Now().Add(2*interval))
	}

	const noSample = `{"type":"heartbeat"}`
	const sampled = `{"type":"heartbeat","round_trip_ms":0.125}`
	firstAt := start.Add(interval)
	first := tick(firstAt, noSample)
	pings.AwaitArmedAt(t, "the heartbeat after the first ping", firstAt.Add(interval))
	pong("unsolicited", 50*time.Microsecond)
	pong(first, 75*time.Microsecond)
	secondAt := firstAt.Add(interval)
	second := tick(secondAt, sampled)
	if second == first {
		t.Fatal("the second ping repeated the first ping's payload")
	}
	pings.AwaitArmedAt(t, "the heartbeat after the second ping", secondAt.Add(interval))
	pong(first, time.Millisecond)
	tick(secondAt.Add(interval), sampled)
}
