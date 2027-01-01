//go:build testhooks

package conversations_test

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync"
	"testing"

	gws "github.com/gorilla/websocket"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestSocketsOpeningAsDispatchShutsDownCloseWithServiceRestart(t *testing.T) {
	t.Parallel()
	held := clocktest.Held()
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{Clock: held, LiveSocketClock: held}, nil)

	const pages = 16
	serving := make([]*testserver.SocketClient, pages)
	for i := range serving {
		serving[i] = rig.DialBuild(t, "dev", apitest.AsUser("alice"))
	}
	rig.Sockets(t, pages)

	type pageRun struct {
		opened   int
		failures []error
		refused  bool
	}
	start, joined := make(chan struct{}), make(chan struct{})
	joinReturned := sync.OnceFunc(func() { close(joined) })
	defer joinReturned()
	pagesCtx, cancelPages := context.WithCancel(context.Background())
	var workers sync.WaitGroup
	testcleanup.Add(t, func() {
		cancelPages()
		testwait.Returns(t, "every page's dialing goroutine to return once the pages were cancelled", workers.Wait)
	})
	dialed := make(chan struct{}, pages)
	runs := make(chan pageRun, pages)
	for range pages {
		workers.Go(func() {
			var run pageRun
			defer func() { runs <- run }()
			select {
			case <-start:
			case <-pagesCtx.Done():
				return
			}
			for last := false; !last && pagesCtx.Err() == nil; {
				select {
				case <-joined:
					last = true
				default:
				}
				conn, release, status, err := dialLiveSocketAsAlice(pagesCtx, testserver.LiveSocketOfBuild(rig, "dev"))
				run.opened++
				if run.opened == 1 {
					dialed <- struct{}{}
				}
				switch {
				case last && err == nil:
					release()
					run.failures = append(run.failures, errors.New("a socket dialed once shutdown's join returned was upgraded; want 503 SHUTTING_DOWN"))
				case last:
					run.refused = status == http.StatusServiceUnavailable
					if !run.refused {
						run.failures = append(run.failures, fmt.Errorf("a socket dialed once shutdown's join returned: %w; want 503 SHUTTING_DOWN", err))
					}
				case err != nil && status != http.StatusServiceUnavailable:
					run.failures = append(run.failures, err)
				case err == nil:
					if err := endsWithServiceRestart(conn); err != nil {
						run.failures = append(run.failures, err)
					}
					release()
				}
			}
		})
	}

	close(start)
	for range pages {
		testwait.Receive(t, "each page's first dial before the signal", dialed)
	}
	rig.Stop()
	returned := make(chan struct{})
	go func() {
		api.ServerBackgroundForTest(rig.Served).Stop()
		api.ServerWaitBackgroundForTest(rig.Served)
		close(returned)
	}()
	testwait.Receive(t, "shutdown's stop and join to return after the signal", returned)
	joinReturned()

	opened, refused := 0, 0
	for range pages {
		run := testwait.Receive(t, "each page's dials to end, every socket it opened ended by Dispatch", runs)
		opened += run.opened
		if run.refused {
			refused++
		}
		for _, err := range run.failures {
			t.Error(err)
		}
	}
	t.Logf("%d sockets served at the signal; %d dialed while Dispatch shut down, %d of them once its join returned", pages, opened, refused)
	if refused != pages {
		t.Fatalf("%d pages were refused 503 SHUTTING_DOWN once the join returned, want every one (%d)", refused, pages)
	}
	if open := core.LiveSocketSetAllForTest(api.ServerLiveSocketsForTest(rig.Served)); len(open) != 0 {
		t.Fatalf("%d sockets in the server's set after its join returned", len(open))
	}
	for i, client := range serving {
		if code, _ := client.CloseCode(t); code != gws.CloseServiceRestart {
			t.Errorf("socket %d, open at the signal, closed with %d, want 1012", i, code)
		}
	}
}

func dialLiveSocketAsAlice(ctx context.Context, url string) (*gws.Conn, func(), int, error) {
	dialer := *gws.DefaultDialer
	dialer.HandshakeTimeout = 0
	stop := func() bool { return false }
	dialer.NetDialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := (&net.Dialer{}).DialContext(ctx, network, address)
		if err != nil {
			return nil, err
		}
		stop = context.AfterFunc(ctx, func() { _ = conn.Close() })
		return conn, nil
	}
	conn, response, err := dialer.DialContext(ctx, url, apitest.AsUser("alice"))
	if err != nil {
		stop()
		status, code := "no response", 0
		if response != nil {
			status, code = response.Status, response.StatusCode
		}
		return nil, nil, code, fmt.Errorf("open %s: %v (%s)", url, err, status)
	}
	return conn, func() {
		stop()
		_ = conn.Close()
	}, http.StatusSwitchingProtocols, nil
}

func endsWithServiceRestart(conn *gws.Conn) error {
	for {
		if _, _, err := conn.ReadMessage(); err != nil {
			if gws.IsCloseError(err, gws.CloseServiceRestart) {
				return nil
			}
			return fmt.Errorf("a socket opened as Dispatch shut down ended with %v, want 1012", err)
		}
	}
}
