package api

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

// sightWatchView is the view kind the sockets of TestLiveSocketsShareOneReadOfWhatTheirCallerSees
// subscribe: a fakeLiveKind, which reads nothing itself, so every read of what a caller sees past
// the upgrade is the socket's own (subscribeLive, watchSight).
const sightWatchView = "sight-watch"

// visibleProjectReads counts each read of what a caller sees (access.VisibleProjectsSQL) the
// server's pool sends, by the person it reads for ($1).
type visibleProjectReads struct {
	mu sync.Mutex
	by map[string]int
}

func (r *visibleProjectReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !strings.Contains(data.SQL, access.Marker+"VisibleProjectsSQL */") {
		return ctx
	}
	person := ""
	if len(data.Args) > 0 {
		if login, ok := data.Args[0].(*string); ok && login != nil {
			person = *login
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.by[person]++
	return ctx
}

func (r *visibleProjectReads) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (r *visibleProjectReads) of(person string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.by[person]
}

// The open live sockets of one caller share one read of what it sees, and read only where what it
// sees may have moved. Two callers hold three sockets and two. With no project private each caller
// sees every row, so its sockets' subscriptions and heartbeats read nothing past the upgrades, and
// one access change costs each caller one read, not one a socket. Once a project is private, each
// heartbeat reads each caller once, the backstop for a change no notification told of, and each
// subscription reads its caller afresh.
//
// The heartbeats run on a fake (liveSocketPingClock) the test moves a heartbeat at a time, and
// each socket's watcher answers every ask (liveSightRechecked), so a count of no read is taken
// once every socket has answered the heartbeat. A subscription's read comes before its kind
// starts it (subscribeLive), so a count is taken once the kind has started each.
//
// Controls: refreshSightLocked reading a viewer that sees every row at a heartbeat, or at a
// subscription (sightAfresh), fails the first count; its reads going around liveViewerCache,
// straight to access.Resolve, fail the count of the access change (three reads and two);
// accessChanged not moving the epoch fails it too (no read, and the sockets keep seeing every row
// once HOME is private); a heartbeat taking any read of its epoch, whatever its age, fails the
// private heartbeats' count (no read); and a subscription taking a read made within a window, as
// a heartbeat does (refreshSight with StreamHeartbeat for sightAfresh), fails the last (no read).
func TestLiveSocketsShareOneReadOfWhatTheirCallerSees(t *testing.T) {
	t.Parallel()
	const heartbeat = 10 * time.Second
	reads := &visibleProjectReads{by: map[string]int{}}
	pings := clocktest.New(time.Now())
	watch := newFakeLiveKind(0, 0)
	rig := newLiveSocketRig(t, testServerOptions{
		tracer: reads, streamHeartbeat: heartbeat,
		liveSocketPingClock: pings, liveSocketClock: clocktest.Held(),
		liveKinds: map[string]liveKind{sightWatchView: watch.kind(false)},
	}, nil)
	var rechecks atomic.Int64
	rig.served.liveSightRechecked = func(*liveSocket) { rechecks.Add(1) }
	createPlainIssue(t, rig.handler, "HOME")

	callers := []struct {
		login   string
		sockets int
	}{{"reader-a", 3}, {"reader-b", 2}}
	var clients []*socketClient
	for _, caller := range callers {
		for range caller.sockets {
			clients = append(clients, rig.dialBuild(t, "dev", asUser(caller.login)))
		}
	}
	sockets := rig.sockets(t, len(clients))

	counted := func() map[string]int {
		at := map[string]int{}
		for _, caller := range callers {
			at[caller.login] = reads.of(caller.login)
		}
		return at
	}
	// readEach fails unless each caller's sockets read what it sees perCaller times, and perSocket
	// times more for each socket of it, since base, and answers the counts now.
	readEach := func(what string, base map[string]int, perCaller, perSocket int) map[string]int {
		t.Helper()
		now := counted()
		for _, caller := range callers {
			want := perCaller + perSocket*caller.sockets
			if got := now[caller.login] - base[caller.login]; got != want {
				t.Fatalf("%s: the %d sockets of %s read what it sees %d times, want %d", what, caller.sockets, caller.login, got, want)
			}
		}
		return now
	}
	awaitRechecks := func(what string, want int64) {
		t.Helper()
		testwait.Until(t, fmt.Sprintf("%s: %d asks of the sockets' watchers answered", what, want), func() (int64, bool) {
			n := rechecks.Load()
			return n, n >= want
		})
	}
	beat := pings.Now()
	heartbeats := func(what string, n int) {
		t.Helper()
		for range n {
			beat = beat.Add(heartbeat)
			pings.AwaitArmedCountAt(t, "every socket's heartbeat", beat, len(sockets))
			want := rechecks.Load() + int64(len(sockets))
			pings.Set(beat)
			awaitRechecks(what, want)
		}
	}
	subscribeEach := func(sub string) {
		t.Helper()
		for _, client := range clients {
			client.send(t, liveSubscribe(sub, LiveView{DeliveryLiveView: DeliveryLiveView{Kind: sightWatchView}}, ""))
			watch.next(t, "the subscription "+sub)
		}
	}
	accessChange := func(what string) {
		t.Helper()
		want := rechecks.Load() + int64(len(sockets))
		rig.served.accessChanged()
		awaitRechecks(what, want)
	}

	base := counted()
	subscribeEach("first")
	heartbeats("the heartbeats with no project private", 3)
	base = readEach("subscriptions and heartbeats with no project private", base, 0, 0)

	accessChange("an access change with no project private")
	base = readEach("one access change with no project private", base, 1, 0)
	heartbeats("the heartbeats after it", 2)
	base = readEach("heartbeats after the access change", base, 0, 0)

	accessWrite(t, rig.database, "make HOME private", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(t.Context(), tx, rig.served.deps.Events, "HOME", model.ProjectPrivate, model.Actor{Kind: "user", ID: "alice"})
		return err
	})
	accessChange("the access change that made HOME private")
	base = readEach("the access change that made HOME private", base, 1, 0)
	for _, socket := range sockets {
		if viewer, _ := socket.currentSight(); viewerSeesEveryRow(viewer) {
			t.Fatalf("a socket of %s holds %+v once HOME is private, want a viewer that does not see every row", socket.caller.ID, viewer)
		}
	}

	heartbeats("the heartbeats with HOME private", 3)
	base = readEach("three heartbeats with HOME private", base, 3, 0)

	subscribeEach("private")
	readEach("subscriptions with HOME private, in the second of a heartbeat's read", base, 0, 1)
}

// sightEndingView is the view kind of TestNoFrameReadBeforeAMoveReachesThePage (sightEndingKind).
const sightEndingView = "sight-ending"

// sightEndingKind is a view kind whose subscription queues frames events as it starts, then holds
// until its socket's viewer moves past the one it started under and ends then (behind), as the
// events and agent views do (liveSight).
type sightEndingKind struct{ frames int }

func (k sightEndingKind) start(ctx context.Context, stream liveStreamer, sub string, _ LiveView, _ *EventsLiveResume) (liveSubscription, *LiveError) {
	sight := sightOf(stream)
	return runSubscription(ctx, func(ctx context.Context) {
		for n := 1; n <= k.frames; n++ {
			if stream.SendWait(ctx, LiveEventFrame{Type: "event", Sub: sub, ID: strconv.Itoa(n), Event: json.RawMessage(`{}`)}) != nil {
				return
			}
		}
		select {
		case <-sight.moved:
		case <-ctx.Done():
			return
		}
		_ = stream.SendWait(ctx, liveEnded(sub, liveEndedBehind))
		<-ctx.Done()
	}), nil
}

// A frame read under what the caller saw before its viewer moved never reaches the page, however
// long it waited for the writer: the writer passes over a frame of an earlier sight generation
// (liveSocket.stale). The ended frame the move brings still goes out, so the page subscribes again.
// The writer is held at a look that found nothing waiting (idleWriterHold) while a subscription
// queues three events, HOME turns private and the access change is heard, which moves the
// caller's viewer; once the subscription has queued its end behind them and the generation has
// moved, the writer is let go, and the page's next frame is that end, with nothing after it but
// the marker's refusal.
//
// Control: the writer writing a frame whatever its generation (stale answering false) sends the
// three events first, and the end check fails.
func TestNoFrameReadBeforeAMoveReachesThePage(t *testing.T) {
	t.Parallel()
	const queued = 3
	rig := newLiveSocketRig(t, testServerOptions{
		// No heartbeat takes a writer's turn while the test holds it, and no pong deadline ends the
		// socket on the wall clock: both run on fakes no one moves.
		liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
		liveKinds: map[string]liveKind{sightEndingView: {start: sightEndingKind{frames: queued}.start}},
	}, nil)
	createPlainIssue(t, rig.handler, "HOME")
	writer := newIdleWriterHold(t)
	rig.served.liveWriterBeforePick = writer.beforePick
	writer.holdNext()
	client := rig.dialBuild(t, "dev", asUser("queue-reader"))
	socket := rig.sockets(t, 1)[0]
	writer.waitHeld(t)

	client.send(t, liveSubscribe("held", LiveView{DeliveryLiveView: DeliveryLiveView{Kind: sightEndingView}}, ""))
	waitUntil(t, fmt.Sprintf("the subscription's %d events queued behind the held writer", queued), func() bool {
		return len(socket.stream) == queued
	})
	accessWrite(t, rig.database, "make HOME private", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(t.Context(), tx, rig.served.deps.Events, "HOME", model.ProjectPrivate, model.Actor{Kind: "user", ID: "alice"})
		return err
	})
	rig.served.accessChanged()
	waitUntil(t, "the move of the viewer: the subscription's end queued behind its events, and the sight generation moved", func() bool {
		return len(socket.stream) == queued+1 && socket.sightGen.Load() == 1
	})
	writer.release()

	if reason := client.endedAs(t, "held"); reason != liveEndedBehind {
		t.Fatalf("the subscription ended %s, want %s", reason, liveEndedBehind)
	}
	sendMarker(t, client)
}
