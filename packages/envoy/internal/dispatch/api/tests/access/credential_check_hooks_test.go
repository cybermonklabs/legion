//go:build testhooks

package access_test

import (
	"encoding/json"
	"net"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type refusedSocketRig struct {
	*testserver.LiveSocketRig
	person *apitest.EndableIdentity
	fake   *clocktest.Fake
	pings  *clocktest.Fake
	closes *clocktest.Fake
	writer *pickHold
	events *testserver.FakeLiveKind
}

func newRefusedSocketRig(t *testing.T, listen func(net.Listener) net.Listener) *refusedSocketRig {
	t.Helper()
	rig := &refusedSocketRig{
		person: &apitest.EndableIdentity{}, fake: clocktest.New(time.Now()), pings: clocktest.New(time.Now()),
		closes: clocktest.New(time.Now()),
		writer: newPickHold(t), events: testserver.NewFakeLiveKind(1, 0),
	}
	rig.LiveSocketRig = testserver.NewLiveSocketRig(t, testserver.TestServerOptions{
		Identity: rig.person, Clock: rig.fake, LiveSocketClock: rig.closes, LiveSocketPingClock: rig.pings,
		LiveKinds: map[string]core.LiveKindForTest{access.LiveEventsViewForTest: rig.events.Kind(true)},
	}, listen)
	(*api.ServerLiveWriterBeforePickForTest(rig.Served)) = rig.writer.beforePick
	return rig
}

func (rig *refusedSocketRig) openHeld(t *testing.T) (*testserver.SocketClient, *core.LiveSocketForTest, *atomic.Int32) {
	t.Helper()
	rig.person.Ended.Store(false)
	rig.writer.holdNext()
	client := rig.OpenBuild(t, gws.DefaultDialer, "dev", nil)
	pinged := &atomic.Int32{}
	client.Conn.SetPingHandler(func(string) error {
		pinged.Add(1)
		return nil
	})
	client.Read()
	socket := rig.Sockets(t, 1)[0]
	if state := rig.writer.WaitHeld(t); state != pickIdle {
		t.Fatalf("the new socket's writer was held at %d, want its idle pick", state)
	}
	return client, socket, pinged
}

func (rig *refusedSocketRig) Refuse(t *testing.T, socket *core.LiveSocketForTest) {
	t.Helper()
	rig.person.Ended.Store(true)
	next := rig.fake.Now().Add(api.ServerDepsForTest(rig.Served).CredentialCheck)
	apitest.AwaitArmedAt(t, rig.fake, "the socket's next check", next)
	rig.fake.Set(next)
	testwait.Receive(t, "the socket's context to end at the check that refused its person", core.LiveSocketCtxForTest(socket).Done())
}

func TestTheLiveSocketWritesNoDataFrameOnceItsContextIsDone(t *testing.T) {
	t.Parallel()
	const rounds = 8
	hubFrame := core.LiveRefusalForTest("hub", apicode.InvalidFrame, "a frame on the hub's queue")
	streamFrame := core.LiveEventFrame{Type: "event", Sub: "stream", ID: "1", Event: json.RawMessage(`{}`)}
	for _, row := range []struct {
		name  string
		ready func(t *testing.T, rig *refusedSocketRig, socket *core.LiveSocketForTest)
	}{
		{"a queued frame", func(t *testing.T, rig *refusedSocketRig, socket *core.LiveSocketForTest) {
			if !socket.Send(hubFrame) {
				t.Fatal("the hub's queue took no frame")
			}
		}},
		{"a stream frame", func(t *testing.T, rig *refusedSocketRig, socket *core.LiveSocketForTest) {
			(*core.LiveSocketStreamForTest(socket)) <- *core.NewLiveStreamFrameForTest(core.LiveStreamFrameFieldsForTest{From: core.NewLiveSubscriptionStreamForTest(core.LiveSubscriptionStreamFieldsForTest{Socket: socket}), Frame: streamFrame})
		}},
		{"the heartbeat frame", func(t *testing.T, rig *refusedSocketRig, socket *core.LiveSocketForTest) {
			next := rig.pings.Now().Add(core.DefaultStreamHeartbeatForTest)
			rig.pings.AwaitArmedAt(t, "the socket's first heartbeat", next)
			rig.pings.Set(next)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newRefusedSocketRig(t, nil)
			for round := range rounds {
				client, socket, pinged := rig.openHeld(t)
				rig.Refuse(t, socket)
				row.ready(t, rig, socket)
				rig.writer.Release()
				code, messages := client.CloseCode(t)
				if code != gws.ClosePolicyViolation || messages != 0 || pinged.Load() != 0 {
					t.Fatalf("round %d: the socket whose context ended with %s ready closed with %d after %d frames and %d pings, want 1008 after none",
						round, row.name, code, messages, pinged.Load())
				}
				rig.Sockets(t, 0)
			}
		})
	}
	t.Run("a stream frame the pick took ahead of a hub frame", func(t *testing.T) {
		t.Parallel()
		held := &testserver.HeldWrites{}
		rig := newRefusedSocketRig(t, held.Listen)
		client, socket, _ := rig.openHeld(t)
		for attempt := 0; ; attempt++ {
			if attempt == 64 {
				t.Fatal("in 64 picks with a hub frame and a stream frame ready the writer never took the stream frame first")
			}
			socket.Send(hubFrame)
			(*core.LiveSocketStreamForTest(socket)) <- *core.NewLiveStreamFrameForTest(core.LiveStreamFrameFieldsForTest{From: core.NewLiveSubscriptionStreamForTest(core.LiveSubscriptionStreamFieldsForTest{Socket: socket}), Frame: streamFrame})
			rig.writer.holdNext()
			rig.writer.Release()
			if rig.writer.WaitHeld(t) == pickTaken {
				break
			}
			client.Refusal(t, "hub", "INVALID_FRAME")
			client.Event(t, "stream")
		}
		held.Hold(t)
		rig.writer.Release()
		apitest.WaitUntil(t, "the writer held inside the hub frame's write", func() bool { return held.Waiting.Load() > 0 })
		rig.Refuse(t, socket)
		held.Release()
		client.Refusal(t, "hub", "INVALID_FRAME")
		if code, messages := client.CloseCode(t); code != gws.ClosePolicyViolation || messages != 0 {
			t.Fatalf("the socket whose context ended with a taken stream frame waiting closed with %d after %d more frames, want 1008 after none", code, messages)
		}
	})
}

// A page that stops reading holds the writer inside one write, where it picks no ended context. Only the close of the
// connection frees that write before its own deadline.
func TestARefusedLiveSocketClosesASecondLaterThoughItsPageStoppedReading(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		hold func(t *testing.T, rig *refusedSocketRig, socket *core.LiveSocketForTest, held func())
	}{
		{"the writer is held in a frame", func(t *testing.T, rig *refusedSocketRig, socket *core.LiveSocketForTest, held func()) {
			socket.Send(core.LiveRefusalForTest("hub", apicode.InvalidFrame, "a frame on the hub's queue"))
			rig.writer.Release()
			held()
			rig.Refuse(t, socket)
		}},
		{"the writer is held in the close frame", func(t *testing.T, rig *refusedSocketRig, socket *core.LiveSocketForTest, held func()) {
			rig.Refuse(t, socket)
			rig.writer.Release()
			held()
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			writes := &testserver.HeldWrites{}
			rig := newRefusedSocketRig(t, writes.Listen)
			client, socket, _ := rig.openHeld(t)
			writes.Hold(t)
			row.hold(t, rig, socket, func() {
				apitest.WaitUntil(t, row.name, func() bool { return writes.Waiting.Load() > 0 })
			})
			end := rig.closes.Now().Add(core.LiveSocketCloseWaitForTest)
			rig.closes.AwaitArmedAt(t, "the close of the refused socket's connection", end)
			rig.closes.Set(end)
			testwait.Receive(t, "the page's connection to end while the write is still held", client.Ended)
			rig.Sockets(t, 0)
		})
	}
}

func TestTheLiveSocketTakesNoSubscribeOnceItsCredentialIsRefused(t *testing.T) {
	t.Parallel()
	rig := newRefusedSocketRig(t, nil)
	client, socket, _ := rig.openHeld(t)
	rig.Refuse(t, socket)
	client.Send(t, testserver.LiveSubscribe("events", testserver.EventsView(), ""))
	client.Send(t, access.LiveUnsubscribe{Type: "unsubscribe", Sub: "events"})
	client.SendText(t, []byte(`{"type":"marker","sub":"marker"}`))
	apitest.WaitUntil(t, "the refusal of the frame sent after the subscribe on the hub's queue", func() bool { return len(core.LiveSocketQueueForTest(socket)) == 1 })
	rig.events.None(t, "a subscribe read once the socket's caller was refused")
	rig.writer.Release()
	if code, messages := client.CloseCode(t); code != gws.ClosePolicyViolation || messages != 0 {
		t.Fatalf("the refused socket closed with %d after %d frames, want 1008 after none", code, messages)
	}
}
