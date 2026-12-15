package api

import (
	"context"
	"fmt"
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

// The open live sockets of one caller share one read of what it sees, and read only where an
// access change may have moved it. Two callers hold three sockets and two. With no project private
// each caller sees every row, so its sockets' subscriptions and heartbeats read nothing past the
// upgrades, and one access change costs each caller one read, not one a socket. Once a project is
// private, each heartbeat reads each caller once, the backstop for a change no notification told
// of, and a subscription takes a read of its caller made within the last second.
//
// The heartbeats run on a fake (liveSocketPingClock) the test moves a heartbeat at a time, and
// each socket's watcher answers every ask (liveSightRechecked), so a count of no read is taken
// once every socket has answered the heartbeat. A subscription's read comes before its kind
// starts it (subscribeLive), so a count is taken once the kind has started each.
//
// Controls: refreshSightLocked reading a viewer that sees every row at a heartbeat fails the first
// count (each caller reads once a heartbeat); its reads going around liveViewerCache, straight to
// access.Resolve, fail the count of the access change (three reads and two); accessChanged not
// moving the epoch fails it too (no read, and the sockets keep seeing every row once HOME is
// private); and a heartbeat taking any read of its epoch, whatever its age, fails the private
// heartbeats' count (no read).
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
	// readEach fails unless each caller's sockets read what it sees want times since base, and
	// answers the counts now.
	readEach := func(what string, base map[string]int, want int) map[string]int {
		t.Helper()
		now := counted()
		for _, caller := range callers {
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
	base = readEach("subscriptions and heartbeats with no project private", base, 0)

	accessChange("an access change with no project private")
	base = readEach("one access change with no project private", base, 1)
	heartbeats("the heartbeats after it", 2)
	base = readEach("heartbeats after the access change", base, 0)

	accessWrite(t, rig.database, "make HOME private", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(t.Context(), tx, rig.served.deps.Events, "HOME", model.ProjectPrivate, model.Actor{Kind: "user", ID: "alice"})
		return err
	})
	accessChange("the access change that made HOME private")
	base = readEach("the access change that made HOME private", base, 1)
	for _, socket := range sockets {
		if viewer, _ := socket.currentSight(); viewerSeesEveryRow(viewer) {
			t.Fatalf("a socket of %s holds %+v once HOME is private, want a viewer that does not see every row", socket.caller.ID, viewer)
		}
	}

	heartbeats("the heartbeats with HOME private", 3)
	base = readEach("three heartbeats with HOME private", base, 3)

	subscribeEach("at-the-heartbeat")
	base = readEach("subscriptions in the heartbeat's second with HOME private", base, 0)
	pings.Set(beat.Add(2 * time.Second))
	subscribeEach("two-seconds-on")
	readEach("subscriptions two seconds past the heartbeat with HOME private", base, 1)
}
