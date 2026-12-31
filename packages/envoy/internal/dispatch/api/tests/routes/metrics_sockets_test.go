//go:build testhooks

package routes_test

import (
	"errors"
	"fmt"
	"strconv"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest/schemapage"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// The first scrape of a process holding two rooms with one writable document socket each and one
// live socket reads 2 rooms and sockets{kind="document"} 2 beside sockets{kind="live"} 1, 3 sockets
// in all. A live socket of a retired build is counted from its upgrade while it waits for its
// page's reply to the close Dispatch sent it, and no longer once the socket has closed. The rows of
// the document sockets alone are docs' TestRoomGaugesCountRoomsSocketsAndEditors.
//
// The wait for the page's close reply runs on the sockets' read-deadline clock, a fake no one moves
// here (liveSocketClock): on the wall clock it ends liveSocketCloseWait after the close, and a scrape
// that a loaded machine makes later than that finds the socket gone.
func TestRoomGaugesCountRoomsSocketsAndEditors(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{Metrics: registry, DocumentSocket: true, DocumentRoomIdle: 100 * time.Millisecond,
		LiveSocketClock: clocktest.Held()}, nil)
	version := strconv.Itoa(pmdoc.SchemaVersion())
	issue := apitest.CreateArtifactIssue(t, rig.Handler)
	for _, name := range []string{"first.md", "second.md"} {
		artifactID := apitest.UploadVersionsTo(t, rig.Handler, issue.Key, name, "# "+name+"\n")
		peer := docstest.Dial(t, "ws://"+rig.Host+"/ws/doc/"+artifactID+"?"+schemapage.Query(), apitest.AsUser("alice"), artifactID, crdt.New())
		if scope, err := peer.AwaitAuthentication(t, version); err != nil || scope != "read-write" {
			t.Fatalf("authenticate alice's page of %s: scope %q, %v; want read-write", name, scope, err)
		}
	}
	rig.Dial(t, apitest.WithBearer("agent-token"))
	sockets := func(kind string) int64 {
		t.Helper()
		read, _ := gaugeOf(t, registry, api.SocketsGaugeForTest, `{kind="`+kind+`"}`)
		return read
	}
	testwait.Until(t, "one scrape reading 2 rooms, 2 document sockets and 1 live socket", func() (string, bool) {
		rooms, _ := gaugeOf(t, registry, "envoy_dispatch_rooms", "")
		document, live := sockets("document"), sockets("live")
		return fmt.Sprintf("rooms %d, document sockets %d, live sockets %d", rooms, document, live),
			rooms == 2 && document == 2 && live == 1 && document+live == 3
	})

	apitest.OneSettledBuild(t, rig.Database)
	retired, _, err := gws.DefaultDialer.Dial(testserver.LiveSocketOfBuild(rig, "/assets/index-old.js"), apitest.AsUser("alice"))
	if err != nil {
		t.Fatalf("open the live socket of a retired build: %v", err)
	}
	defer retired.Close()
	retired.SetCloseHandler(func(int, string) error { return nil })
	if deadline, bounded := testwait.GiveUpAt(t); bounded {
		_ = retired.SetReadDeadline(deadline)
	}
	var closed *gws.CloseError
	if _, _, err := retired.ReadMessage(); !errors.As(err, &closed) {
		t.Fatalf("the retired build's socket ended with %v, want Dispatch's close", err)
	}
	testwait.Eventually(t, "sockets{kind=\"live\"} to read 2 while the retired build's socket waits for its page's close reply", func() bool {
		return sockets("live") == 2
	})
	_ = retired.Close()
	testwait.Until(t, "the retired build's socket to leave the count once it closed", func() (string, bool) {
		live := sockets("live")
		return fmt.Sprintf("live sockets %d", live), live == 1
	})
}
