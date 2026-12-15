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
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// sightWatchView is the view kind the sockets of TestLiveSocketsShareOneReadOfWhatTheirCallerSees
// subscribe: a fakeLiveKind, which reads nothing itself, so every read of what a caller sees past
// the upgrade is the socket's own (subscribeLive, watchSight).
const sightWatchView = "sight-watch"

// anyPrivateStatement is the statement access.AnyProjectPrivate sends, the private watch's one
// read (access.PrivateWatch).
const anyPrivateStatement = "select exists (select 1 from projects where visibility = 'private')"

// visibleProjectReads counts each read of what a caller sees (access.VisibleProjectsSQL) the
// server's pool sends, by the person it reads for ($1), and each read of whether any project is
// private (anyPrivateStatement).
type visibleProjectReads struct {
	mu      sync.Mutex
	by      map[string]int
	private int
}

func (r *visibleProjectReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case strings.Contains(data.SQL, anyPrivateStatement):
		r.private++
	case strings.Contains(data.SQL, access.Marker+"VisibleProjectsSQL */"):
		person := ""
		if len(data.Args) > 0 {
			if login, ok := data.Args[0].(*string); ok && login != nil {
				person = *login
			}
		}
		r.by[person]++
	}
	return ctx
}

func (r *visibleProjectReads) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (r *visibleProjectReads) of(person string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.by[person]
}

func (r *visibleProjectReads) privateReads() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.private
}

// The open live sockets of one caller share one read of what it sees, and read only where what it
// sees may have moved. Two callers hold three sockets and two. While no project is private each
// caller sees every row, and nothing reads a caller, whatever access changes come: subscriptions
// and heartbeats read nothing past the upgrades, and a relayed project.created and an access
// announcement each cost the process one read of whether any project is private
// (access.PrivateWatch), shared by every socket, and no read of a caller. Once a project is made
// private, which the relay announces, each caller is read once, not once a socket; each heartbeat
// then reads each caller once, the backstop for a change no notification told of, and each
// subscription reads its caller afresh. Once the last private project turns public again, which the
// relay and an announcement each tell of, no caller is read: each full member's socket widens what
// it holds to every row on the watch's answer alone, and its next subscription starts there.
//
// The heartbeats run on a fake (liveSocketPingClock) the test moves a heartbeat at a time, and
// each socket's watcher answers every ask (liveSightRechecked), so a count of no read is taken
// once every socket has answered the heartbeat. A subscription's read comes before its kind
// starts it (subscribeLive), so a count is taken once the kind has started each. The events view
// resolves its caller at the relayed project.created before it sends that event (live_events.go),
// so that read is counted once the event has arrived.
//
// Controls: refreshSightLocked keying its skip on the epoch alone, reading each caller past every
// access change as the round before did, fails the count with no project private (the events
// view's caller reads at the project.created, and each caller at the announcement); the watch
// reading for every ask fails the count of its reads; refreshSightLocked reading a viewer that
// sees every row at a heartbeat, or at a subscription (sightAfresh), fails the first count; its
// reads going around liveViewerCache, straight to access.Resolve, fail the count once HOME is
// private (three reads and two); a heartbeat taking any read of its epoch, whatever its age, fails
// the private heartbeats' count (no read); a subscription taking a read made within a window, as a
// heartbeat does (refreshSight with StreamHeartbeat for sightAfresh), fails the private
// subscriptions' count (no read); and refreshSightLocked reading each open caller again once the
// watch answers that no project is private, in place of widening the viewer it holds, fails the
// count once HOME is public (a read for each caller).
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
	private := access.NewPrivateWatch(rig.served.deps.Store.Pool)
	rig.served.deps.PrivateWatch = private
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
	// announce is what cmd/dispatch's listener does on an access announcement: the watch moves
	// first, then every socket is asked.
	announce := func(what string) {
		t.Helper()
		want := rechecks.Load() + int64(len(sockets))
		private.Moved()
		rig.served.accessChanged()
		awaitRechecks(what, want)
	}

	base := counted()
	subscribeEach("first")
	heartbeats("the heartbeats with no project private", 3)
	base = readEach("subscriptions and heartbeats with no project private", base, 0, 0)
	if got := reads.privateReads(); got != 0 {
		t.Fatalf("subscriptions and heartbeats with no access change read whether any project is private %d times, want none", got)
	}

	subscribeEvents(t, clients[0], "feed", nil)
	createPlainIssue(t, rig.handler, "NEWPUB")
	eventOfType(t, clients[0], "feed", "project.created")
	announce("an access announcement with no project private")
	heartbeats("the heartbeats after it", 2)
	subscribeEach("second")
	base = readEach("a relayed project.created, an announcement, heartbeats and subscriptions with no project private", base, 0, 0)
	if got := reads.privateReads(); got != 2 {
		t.Fatalf("a relayed project.created and an access announcement read whether any project is private %d times, want once each", got)
	}

	want := rechecks.Load() + int64(len(sockets))
	accessWrite(t, rig.database, "make HOME private", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(t.Context(), tx, rig.served.deps.Events, "HOME", model.ProjectPrivate, model.Actor{Kind: "user", ID: "alice"})
		return err
	})
	awaitRechecks("the relayed project.access_changed that made HOME private", want)
	base = readEach("the relayed project.access_changed that made HOME private", base, 1, 0)
	for _, socket := range sockets {
		if viewer, _ := socket.currentSight(); viewerSeesEveryRow(viewer) {
			t.Fatalf("a socket of %s holds %+v once HOME is private, want a viewer that does not see every row", socket.caller.ID, viewer)
		}
	}
	// feed sent NEWPUB-1's issue.created after the project.created read above, and ends behind as
	// its caller's viewer moved once HOME turned private: both are read off here, so feed-public's
	// frames below are the next clients[0] reads.
	for {
		frame := eventFeedFrame(t, clients[0], "the rest of feed, through its end once HOME turned private")
		if ended, ok := frame.(LiveEnded); ok && ended.Sub == "feed" {
			if ended.Reason != liveEndedBehind {
				t.Fatalf("feed ended %s once HOME turned private, want %s", ended.Reason, liveEndedBehind)
			}
			break
		}
		if event, ok := frame.(LiveEventFrame); !ok || event.Sub != "feed" {
			t.Fatalf("clients[0] read %+v before feed's end, want only feed's events", frame)
		}
	}

	heartbeats("the heartbeats with HOME private", 3)
	base = readEach("three heartbeats with HOME private", base, 3, 0)

	subscribeEach("private")
	readEach("subscriptions with HOME private, in the second of a heartbeat's read", base, 0, 1)

	subscribeEvents(t, clients[0], "feed-public", nil)
	base, privateBefore := counted(), reads.privateReads()
	want = rechecks.Load() + int64(len(sockets))
	accessWrite(t, rig.database, "make HOME public", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(t.Context(), tx, rig.served.deps.Events, "HOME", model.ProjectPublic, model.Actor{Kind: "user", ID: "alice"})
		return err
	})
	awaitRechecks("the relayed project.access_changed that made HOME public", want)
	announce("the announcement that HOME is public")
	subscribeEach("public")
	readEach("HOME turned public, relayed and announced, and the subscriptions after it", base, 0, 0)
	if got := reads.privateReads() - privateBefore; got < 1 || got > 2 {
		t.Fatalf("HOME turned public, relayed and announced, read whether any project is private %d times, want once for one of the two at least and once for each at most", got)
	}
	for _, socket := range sockets {
		if viewer, _ := socket.currentSight(); !viewerSeesEveryRow(viewer) {
			t.Fatalf("a socket of %s holds %+v once HOME is public again, want a viewer that sees every row", socket.caller.ID, viewer)
		}
	}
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

// A frame read under what the caller saw before its viewer moved never reaches the page once the
// socket holds the new viewer, however long it waited for the writer and on whichever queue: the
// writer checks and writes each frame under admit, which a move takes to install the viewer and
// mark the sight generation moving (takeSight), and passes over a frame of an earlier generation,
// or one the hub sent while the move was ending its views (liveSocket.stale). The ended frames the
// move brings still go out, so the page subscribes again.
//
// The socket holds a delivery view (pipe, which the rig answers DELIVERY_NOT_CONFIGURED and keeps)
// and a subscription that queues three events while the writer is held at a look that found
// nothing waiting (idleWriterHold). A hub frame of pipe waits on the hub's queue. The test then
// holds the hub's lock, so the move it brings next, HOME turned private and the access change
// heard, stops at the hub's end of pipe, having installed the viewer; a second hub frame of pipe
// comes in that window, as one the hub sent before the move took its lock would. Once the
// subscription's end has queued behind its events, the writer is let go. Whichever queue its pick
// takes first, both hub frames come before any stream frame: a stream frame picked while the hub's
// queue holds one waits behind it (write's taken). So the page's next frame is the subscription's
// end, and once the hub's lock is let go, pipe's end, with nothing after them but the marker's
// refusal.
//
// Controls, each of which writes a frame ahead of the subscription's end, whatever the pick: the
// generation moving only after the hub's end (takeSight installing the viewer with no mark) writes
// the first hub frame; write's hub-queue case writing its frame with writeFrame, not through
// writeAdmitted, writes it too; stale counting a frame stamped with the moving generation current
// (gen >= the generation) writes the second; write's stream case writing its frame with writeFrame
// writes an event; and writeAdmitted with no stale check writes the first hub frame.
func TestNoFrameReadBeforeAMoveReachesThePage(t *testing.T) {
	t.Parallel()
	const queued = 3
	rig := newLiveSocketRig(t, testServerOptions{
		// No heartbeat takes a writer's turn while the test holds it, and no pong deadline ends the
		// socket on the wall clock: both run on fakes no one moves.
		liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
		liveKinds: map[string]liveKind{sightEndingView: {start: sightEndingKind{frames: queued}.start}},
	}, nil)
	recomputes := observeHubRecomputes(rig.served.deliveryHub)
	createPlainIssue(t, rig.handler, "HOME")
	writer := newIdleWriterHold(t)
	rig.served.liveWriterBeforePick = writer.beforePick
	writer.holdNext()
	client := rig.dialBuild(t, "dev", asUser("queue-reader"))
	socket := rig.sockets(t, 1)[0]
	writer.waitHeld(t)

	client.send(t, deliverySubscribe("pipe", livePipelineView(nil)))
	recomputes.awaitQueued(t, "the hub answers pipe", socket, 1)
	writer.holdNext()
	writer.release()
	writer.waitHeld(t)
	client.refusal(t, "pipe", "DELIVERY_NOT_CONFIGURED")

	client.send(t, liveSubscribe("held", LiveView{DeliveryLiveView: DeliveryLiveView{Kind: sightEndingView}}, ""))
	waitUntil(t, fmt.Sprintf("the subscription's %d events queued behind the held writer", queued), func() bool {
		return len(socket.stream) == queued
	})
	pipeFrame := func(seq string) DeliveryLiveSnapshot {
		return DeliveryLiveSnapshot{Type: "snapshot", Sub: "pipe", Seq: seq, Body: json.RawMessage(`{}`)}
	}
	socket.Send(pipeFrame("1"))

	hub := rig.served.deliveryHub
	hub.mu.Lock()
	unlockHub := sync.OnceFunc(hub.mu.Unlock)
	testcleanup.Add(t, unlockHub)
	accessWrite(t, rig.database, "make HOME private", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(t.Context(), tx, rig.served.deps.Events, "HOME", model.ProjectPrivate, model.Actor{Kind: "user", ID: "alice"})
		return err
	})
	rig.served.accessChanged()
	waitUntil(t, "the move of the viewer, stopped at the hub's end of pipe: the new viewer held and the subscription's end queued", func() bool {
		viewer, _ := socket.currentSight()
		return !viewerSeesEveryRow(viewer) && len(socket.stream) == queued+1
	})
	socket.Send(pipeFrame("2"))
	writer.release()

	if reason := client.endedAs(t, "held"); reason != liveEndedBehind {
		t.Fatalf("the subscription ended %s, want %s", reason, liveEndedBehind)
	}
	unlockHub()
	if reason := client.endedAs(t, "pipe"); reason != liveEndedBehind {
		t.Fatalf("the delivery view ended %s, want %s", reason, liveEndedBehind)
	}
	sendMarker(t, client)
}
