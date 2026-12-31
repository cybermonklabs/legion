//go:build testhooks

package conversations_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func upgradedPair(t *testing.T) (served, client *gws.Conn) {
	t.Helper()
	upgraded := make(chan *gws.Conn, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&gws.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		upgraded <- conn
	}))
	testcleanup.Add(t, server.Close)
	client, response, err := apitest.DialLive(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatalf("dial the test server: %v", err)
	}
	_ = response.Body.Close()
	testcleanup.Add(t, func() { _ = client.Close() })
	served = testwait.Receive(t, "the server's end of the upgraded connection", upgraded)
	testcleanup.Add(t, func() { _ = served.Close() })
	return served, client
}

func TestARenewedLiveSocketReadDeadlineLiftsTheOneItsTimerApplied(t *testing.T) {
	t.Parallel()
	served, client := upgradedPair(t)
	deadlines := clocktest.New(time.Now())
	socket := access.NewLiveSocketForTest(t.Context(), served, nil, deadlines)
	testcleanup.Add(t, core.LiveSocketStopReadDeadlineFuncForTest(socket))

	const wait = time.Second
	core.LiveSocketAwaitPongForTest(socket, wait)
	deadlines.Advance(wait)
	core.LiveSocketAwaitPongForTest(socket, wait)

	if err := client.WriteMessage(gws.TextMessage, []byte("after the renewal")); err != nil {
		t.Fatalf("the client's write: %v", err)
	}
	type read struct {
		data []byte
		err  error
	}
	reads := make(chan read, 1)
	go func() {
		_, data, err := served.ReadMessage()
		reads <- read{data, err}
	}()
	got := testwait.Receive(t, "the server's read after the renewal", reads)
	if got.err != nil {
		t.Fatalf("the read after the renewed deadline failed (%v): the renewal left the deadline its timer had set on the connection, so a page that answered in time was cut off", got.err)
	}
	if string(got.data) != "after the renewal" {
		t.Fatalf("the read after the renewal got %q, want the client's message", got.data)
	}
}
