//go:build testhooks

package routes_test

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const joinTestFrame = 10 * time.Millisecond

var joinedKinds = []string{
	"sockets", "listeners", "detached", "subscriptions", "agent_subscriptions", "socket_handlers", "interrupts",
	"hub", "relay", "delivery_changes", "fetches", "test_hooks", "workers", "horizon", "socket_access",
}

var passableKinds = []string{"agent_subscriptions", "interrupts"}

func TestShutdownJoinsEveryKindBeforeThePoolsClose(t *testing.T) {
	t.Parallel()
	for _, outlivesExit := range []bool{false, true} {
		for _, last := range joinedKinds {
			if outlivesExit && slices.Contains(passableKinds, last) {
				continue
			}
			name := last + " released last"
			if outlivesExit {
				name = "past the exit deadline, " + name
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				testwait.Bubble(t, func(t testing.TB) { joinEveryKind(t, outlivesExit, last) })
			})
		}
	}
}

func joinEveryKind(t testing.TB, outlivesExit bool, last string) {
	logged, logger := apitest.ServerLog()
	lifetime, endLifetime := context.WithCancel(t.Context())
	defer endLifetime()
	served := api.RegisterForTest(http.NewServeMux(), lifetime, core.Deps{CredentialCheck: time.Hour, LiveSocketClock: clocktest.Held(), Logger: logger})
	served.Hooks.Fanout = &core.TestHookFanout{Server: served.Server, Lifetime: lifetime}
	core.GitHubSnippetFilesInitForTest(api.ServerGithubSnippetsForTest(served))

	var mu sync.Mutex
	var ended []string
	note := func(what string) {
		mu.Lock()
		defer mu.Unlock()
		ended = append(ended, what)
	}
	releases := map[string]func(){}
	defer func() {
		for _, release := range releases {
			release()
		}
	}()
	hold := func(kind string) <-chan struct{} {
		release := make(chan struct{})
		releases[kind] = sync.OnceFunc(func() { close(release) })
		return release
	}

	for _, member := range []struct {
		kind string
		work *duty.Work
	}{
		{"listeners", &served.AgentListeners},
		{"detached", api.ServerDetachedForTest(served)},
		{"interrupts", &served.AgentInterrupts},
		{"hub", &served.DeliveryHub.Running},
		{"relay", &served.RelayJoin},
		{"delivery_changes", served.DeliveryChanges.Work()},
		{"horizon", &served.HorizonObserver},
		{"socket_access", &served.SocketAccessRefresh},
		{"test_hooks", &served.Hooks.Fanout.Running},
	} {
		release := hold(member.kind)
		if !member.work.Go(func() {
			defer note(member.kind)
			<-release
		}) {
			t.Fatalf("the server refused a goroutine of %s before its shutdown", member.kind)
		}
	}
	agentSubscription := hold("agent_subscriptions")
	api.ServerRunSubscriptionForTest(served, t.Context(), &served.AgentSubscriptions, func(context.Context) {
		defer note("agent_subscriptions")
		<-agentSubscription
	})
	worker := hold("workers")
	if !served.GoReadWorker(func() {
		defer note("workers")
		<-worker
	}) {
		t.Fatal("the server refused a read worker before its shutdown")
	}
	fetch := hold("fetches")
	fetching := make(chan struct{})
	go func() {
		_, _ = api.ServerGithubSnippetsForTest(served).Shared(context.Background(), "held", func() (core.GitHubSnippetFile, bool, error) {
			return core.GitHubSnippetFile{}, false, nil
		}, func(core.GitHubSnippetFile, error) {}, func(context.Context) (core.GitHubSnippetFile, error) {
			defer note("fetches")
			close(fetching)
			<-fetch
			return core.GitHubSnippetFile{}, nil
		})
	}()
	testwait.Receive(t, "the shared snippet fetch to start", fetching)

	openServer, openClient := net.Pipe()
	releases["sockets"] = sync.OnceFunc(func() { _ = openClient.Close() })
	openClosed := make(chan socketClose, 1)
	go readSocketClose(openClient, openClosed)
	opened := closeNoted{Conn: openServer, closed: sync.OnceFunc(func() { note("sockets") })}
	go api.ServerServeLiveSocketForTest(served, pipedUpgrade{ResponseRecorder: httptest.NewRecorder(), conn: opened}, upgradeRequest("/ws/live"))
	testwait.Until(t, "the open live socket to be served (the live sockets the server holds)", func() (int, bool) {
		count := len(core.LiveSocketSetAllForTest(api.ServerLiveSocketsForTest(served)))
		return count, count == 1
	})

	lateServer, lateClient := net.Pipe()
	releases["socket_handlers"] = sync.OnceFunc(func() { _ = lateClient.Close() })
	upgrade := make(chan struct{})
	upgradeLate := sync.OnceFunc(func() { close(upgrade) })
	defer upgradeLate()
	lateEntered := make(chan struct{})
	lateClosed := make(chan socketClose, 1)
	go readSocketClose(lateClient, lateClosed)
	late := api.ServerWhileCallerResolvesForTest(served, func(*http.Request) error { return nil }, nil, func(w http.ResponseWriter, r *http.Request) {
		defer note("socket_handlers")
		close(lateEntered)
		<-upgrade
		api.ServerServeLiveSocketForTest(served, w, r)
	})
	go late(pipedUpgrade{ResponseRecorder: httptest.NewRecorder(), conn: lateServer}, upgradeRequest("/ws/live"))
	testwait.Receive(t, "the late socket's handler to start before its upgrade", lateEntered)

	quit := make(chan struct{})
	defer close(quit)
	streamEnded := make(chan struct{})
	go func() {
		defer close(streamEnded)
		var frame chan struct{}
		defer func() {
			if frame != nil {
				close(frame)
			}
		}()
		for {
			next := make(chan struct{})
			if !api.ServerDetachedForTest(served).Go(func() { <-next }) {
				return
			}
			if frame != nil {
				close(frame)
			}
			frame = next
			select {
			case <-time.After(joinTestFrame):
			case <-quit:
				return
			}
		}
	}()

	endLifetime()
	if got := testwait.Receive(t, "the open socket's close frame once the server's lifetime ended", openClosed); got.err != nil || got.code != gws.CloseServiceRestart {
		t.Fatalf("the open socket closed with code %d (%v) when the server's lifetime ended, want %d", got.code, got.err, gws.CloseServiceRestart)
	}
	feed, endFeed := context.WithCancel(t.Context())
	releases["subscriptions"] = endFeed
	page := &unreadPage{reached: make(chan struct{}), ended: func() { note("subscriptions") }}
	api.ServerStartEventsSubscriptionForTest(served, feed, page, "feed", nil)
	testwait.Receive(t, "the event feed the relay refused once the server's lifetime ended to send its end to a page that reads nothing", page.reached)

	synctest.Wait()
	api.ServerBackgroundForTest(served).Stop()
	synctest.Wait()
	want := map[string]int{
		"listeners": 1, "detached": 2, "sockets": 1, "socket_handlers": 1, "subscriptions": 1, "agent_subscriptions": 1,
		"interrupts": 1, "hub": 1, "relay": 1, "delivery_changes": 1, "fetches": 1, "workers": 1, "horizon": 1, "socket_access": 1, "test_hooks": 1,
	}
	if got := api.ServerBackgroundForTest(served).Running(); !maps.Equal(got, want) {
		t.Fatalf("once admission stopped the server counts %v, want one held goroutine of every kind, the handler of the socket still before "+
			"its upgrade, and the stream's current frame beside the held detached work: %v", got, want)
	}

	joined := make(chan time.Time, 1)
	go func() {
		api.ServerWaitBackgroundForTest(served)
		note("the join")
		joined <- time.Now()
	}()
	synctest.Wait()
	requireJoinHolds(t, joined, "every kind still held")
	upgradeLate()
	if got := testwait.Receive(t, "the close frame of the socket upgraded once admission stopped", lateClosed); got.err != nil || got.code != gws.CloseServiceRestart {
		t.Fatalf("the socket upgraded once admission stopped sent close code %d (%v), want %d", got.code, got.err, gws.CloseServiceRestart)
	}
	time.Sleep(2 * joinTestFrame)
	synctest.Wait()
	requireJoinHolds(t, joined, "every kind still held, the late socket's close handshake included")

	order := append(slices.DeleteFunc(slices.Clone(joinedKinds), func(kind string) bool { return kind == last }), last)
	if outlivesExit {
		deadline := time.Now().Add(time.Minute)
		api.ServerNatsExitForTest(served).Arm(deadline)
		time.Sleep(time.Until(deadline))
		synctest.Wait()
		warning := logged.Lines(api.BackgroundExitWarningForTest)
		if strings.Count(warning, api.BackgroundExitWarningForTest) != 1 || !strings.Contains(warning, "level=WARN") {
			t.Fatalf("at the exit deadline shutdown logged %q, want one WARN that names the kinds it passes:\n%s", warning, logged.String())
		}
		for _, kind := range joinedKinds {
			passable := slices.Contains(passableKinds, kind)
			if named := strings.Contains(warning, " "+kind+"=1"); named != passable {
				t.Fatalf("the exit deadline's WARN names %s: %t, want %t: it passes only the agent subscriptions and the agent interrupts, "+
					"each with its count, and waits for every other kind:\n%s", kind, named, passable, warning)
			}
		}
		requireJoinHolds(t, joined, "every kind but the two it passed still held past the exit deadline")
		order = slices.DeleteFunc(order, func(kind string) bool { return slices.Contains(passableKinds, kind) })
	}
	for index, kind := range order {
		releases[kind]()
		synctest.Wait()
		if index < len(order)-1 {
			requireJoinHolds(t, joined, strings.Join(order[index+1:], ", ")+" still held")
		}
	}
	var joinedAt time.Time
	select {
	case joinedAt = <-joined:
	default:
		t.Fatalf("the join had not returned once every goroutine it waits for ended; the server still counts %v", api.ServerBackgroundForTest(served).Running())
	}
	select {
	case <-streamEnded:
	default:
		t.Fatal("the stream that starts detached work for each frame was still running when the join returned")
	}
	mu.Lock()
	got := slices.Clone(ended)
	mu.Unlock()
	at := slices.Index(got, "the join")
	for _, kind := range order {
		if index := slices.Index(got, kind); index < 0 || index > at {
			t.Fatalf("the join returned before the held goroutine of %s ended, so the pools would close while it ran (in the order they ended: %v)", kind, got)
		}
	}
	if outlivesExit {
		for _, kind := range passableKinds {
			if slices.Contains(got, kind) {
				t.Fatalf("the passed %s goroutine ended before the join returned, so the test held nothing past the exit deadline (in the order they ended: %v)", kind, got)
			}
			releases[kind]()
		}
	} else if warning := logged.Lines(api.BackgroundExitWarningForTest); warning != "" {
		t.Fatalf("the join logged %q with no exit deadline armed", warning)
	}
	synctest.Wait()
	if left := api.ServerBackgroundForTest(served).Running(); len(left) != 0 {
		t.Fatalf("the server still counts %v once every held goroutine ended", left)
	}
	t.Logf("the join returned at %v, once %v had ended in that order", joinedAt, got)
}

func TestTheJoinEndsWithinTheUpgradeBoundOfASocketWhose101IsStuck(t *testing.T) {
	t.Parallel()
	const margin = time.Second
	testwait.Bubble(t, func(t testing.TB) {
		served := api.RegisterForTest(http.NewServeMux(), t.Context(), core.Deps{CredentialCheck: time.Hour, LiveSocketClock: clocktest.Held()})
		socket, page := net.Pipe()
		defer func() { _ = page.Close() }()
		entered, upgrade, handled := make(chan struct{}), make(chan struct{}), make(chan struct{})
		handler := api.ServerWhileCallerResolvesForTest(served, func(*http.Request) error { return nil }, nil, func(w http.ResponseWriter, r *http.Request) {
			close(entered)
			<-upgrade
			api.ServerServeLiveSocketForTest(served, w, r)
		})
		go func() {
			defer close(handled)
			handler(pipedUpgrade{ResponseRecorder: httptest.NewRecorder(), conn: socket}, upgradeRequest("/ws/live"))
		}()
		testwait.Receive(t, "the socket's handler to start before its upgrade", entered)
		api.ServerBackgroundForTest(served).Stop()
		joined := make(chan time.Time, 1)
		go func() {
			api.ServerWaitBackgroundForTest(served)
			joined <- time.Now()
		}()
		close(upgrade)
		upgraded := time.Now()

		time.Sleep(docs.UpgradeWriteWait - joinTestFrame)
		synctest.Wait()
		requireJoinHolds(t, joined, "the socket's 101 still in its write to a page that reads nothing, short of the upgrade's bound")
		time.Sleep(joinTestFrame + margin)
		synctest.Wait()
		select {
		case at := <-joined:
			if took := at.Sub(upgraded); took > docs.UpgradeWriteWait+margin {
				t.Fatalf("the join returned %v after the upgrade began, past the upgrade's bound %v and its margin %v", took, docs.UpgradeWriteWait, margin)
			}
		default:
			t.Fatalf("the join had not returned %v after the upgrade began, past the upgrade's bound %v: the 101's write to a page that reads "+
				"nothing still holds the socket's handler (the server counts %v)", docs.UpgradeWriteWait+margin, docs.UpgradeWriteWait, api.ServerBackgroundForTest(served).Running())
		}
		select {
		case <-handled:
		default:
			t.Fatal("the join returned while the socket's handler still ran")
		}
	})
}

func requireJoinHolds(t testing.TB, joined <-chan time.Time, held string) {
	t.Helper()
	select {
	case <-joined:
		t.Fatalf("the join returned with %s, so the pools would close while they ran", held)
	default:
	}
}

func upgradeRequest(target string) *http.Request {
	request := httptest.NewRequest(http.MethodGet, target, nil)
	request.Header.Set("Connection", "Upgrade")
	request.Header.Set("Upgrade", "websocket")
	request.Header.Set("Sec-WebSocket-Version", "13")
	request.Header.Set("Sec-WebSocket-Key", base64.StdEncoding.EncodeToString([]byte("a sixteen-byte k")))
	return core.AdmitCallerForTest(request, core.ResolvedCallerForTest{Actor: model.Actor{Kind: "user", ID: "alice"}})
}

type pipedUpgrade struct {
	*httptest.ResponseRecorder
	conn net.Conn
}

func (w pipedUpgrade) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return w.conn, bufio.NewReadWriter(bufio.NewReader(w.conn), bufio.NewWriter(w.conn)), nil
}

type closeNoted struct {
	net.Conn
	closed func()
}

func (c closeNoted) Close() error {
	c.closed()
	return c.Conn.Close()
}

type unreadPage struct {
	reached chan struct{}
	once    sync.Once
	ended   func()
}

func (p *unreadPage) SendWait(ctx context.Context, _ any) error {
	p.once.Do(func() { close(p.reached) })
	<-ctx.Done()
	p.ended()
	return ctx.Err()
}

func (*unreadPage) Holds(string) bool { return false }

type socketClose struct {
	code int
	err  error
}

func readSocketClose(conn net.Conn, closed chan<- socketClose) {
	reader := bufio.NewReader(conn)
	response, err := http.ReadResponse(reader, nil)
	if err == nil && response.StatusCode != http.StatusSwitchingProtocols {
		err = fmt.Errorf("the upgrade answered %s", response.Status)
	}
	for err == nil {
		var head [2]byte
		if _, err = io.ReadFull(reader, head[:]); err != nil {
			break
		}
		size := uint64(head[1] & 0x7f)
		switch size {
		case 126:
			var extended [2]byte
			_, err = io.ReadFull(reader, extended[:])
			size = uint64(binary.BigEndian.Uint16(extended[:]))
		case 127:
			var extended [8]byte
			_, err = io.ReadFull(reader, extended[:])
			size = binary.BigEndian.Uint64(extended[:])
		}
		if err != nil {
			break
		}
		payload := make([]byte, size)
		if _, err = io.ReadFull(reader, payload); err != nil {
			break
		}
		if head[0]&0x0f == gws.CloseMessage {
			if len(payload) < 2 {
				err = errors.New("a close frame that holds no code")
				break
			}
			closed <- socketClose{code: int(binary.BigEndian.Uint16(payload))}
			return
		}
	}
	closed <- socketClose{err: err}
}
