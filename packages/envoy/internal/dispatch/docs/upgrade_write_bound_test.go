package docs

import (
	"context"
	"encoding/base64"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type firstWriteSeen struct {
	net.Conn
	seen chan time.Time
	once sync.Once
}

func (c *firstWriteSeen) Write(body []byte) (int, error) {
	c.once.Do(func() { c.seen <- time.Now() })
	return c.Conn.Write(body)
}

func TestADocumentSocketWhose101IsStuckEndsItsHandlerAndTheJoinWithinTheUpgradeBound(t *testing.T) {
	t.Parallel()
	const margin = 2 * time.Second
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, "First.\n")
	socket, page := net.Pipe()
	testcleanup.Add(t, func() { _ = page.Close() })
	conn := &firstWriteSeen{Conn: socket, seen: make(chan time.Time, 1)}
	request := httptest.NewRequest(http.MethodGet, "/ws/doc/"+artifactID, nil)
	request.Header.Set("Connection", "Upgrade")
	request.Header.Set("Upgrade", "websocket")
	request.Header.Set("Sec-WebSocket-Version", "13")
	request.Header.Set("Sec-WebSocket-Key", base64.StdEncoding.EncodeToString([]byte("a sixteen-byte k")))
	request.Header.Set("X-Dispatch-User", "alice")

	handled := make(chan time.Time, 1)
	go func() {
		service.ServeHTTP(&hijackedWriter{conn: conn}, request)
		handled <- time.Now()
	}()
	started := testwait.Receive(t, "the socket's 101 to begin its write to a page that reads nothing", conn.seen)
	joined := make(chan time.Time, 1)
	go func() {
		_ = service.srv.Shutdown(context.Background())
		joined <- time.Now()
	}()

	testwait.Quiet(t, "the socket's handler to return", handled, time.Until(started.Add(UpgradeWriteWait-time.Second)),
		"the 101's write waits on a page that reads nothing until the upgrade's bound ends it, and no state shows an end before that bound")
	for _, end := range []struct {
		what string
		at   <-chan time.Time
	}{
		{"the socket's handler", handled},
		{"ygo's join of the handlers it serves", joined},
	} {
		at, returned := testwait.Within(end.at, time.Until(started.Add(UpgradeWriteWait+margin)))
		if !returned {
			t.Fatalf("%s had not returned %v after the 101's write began, past the upgrade's bound %v and its margin %v: "+
				"the write to a page that reads nothing still holds the socket", end.what, UpgradeWriteWait+margin, UpgradeWriteWait, margin)
		}
		if took := at.Sub(started); took < UpgradeWriteWait-time.Second {
			t.Fatalf("%s returned %v after the 101's write began, before the upgrade's bound %v", end.what, took, UpgradeWriteWait)
		}
	}
}
