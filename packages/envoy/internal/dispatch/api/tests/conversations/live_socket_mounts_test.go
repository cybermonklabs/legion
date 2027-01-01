//go:build testhooks

package conversations_test

import (
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// The live socket's mount signals its upgrade's resolution (liveUpgradeResolved, which the sight
// gate's viewer read sends, liveSocketViewer): the socket's checks start only once it has, so a
// mount whose chain never sends it leaves its socket unchecked for its whole life
// (WhileCallerResolves). The server is mounted as a checkProcess mounts it, on a
// routing.RecordingMux, which records each pattern register mounted, with a fake clock and a check
// each second. register mounts liveSocketPattern once: a mux serves a path from one mount, so a
// second would be one no dial reaches. That mount is dialled with the shared bearer: its socket
// carries the signal closed, and its first check is armed one check after the open.
//
// Control: liveSocketViewer without its call of liveUpgradeResolved fails at the signal.
func TestTheLiveSocketsMountSignalsItsUpgradesResolution(t *testing.T) {
	t.Parallel()
	const check = time.Second
	mux := &routing.RecordingMux{}
	process := testserver.NewCheckProcessOn(t, storetest.Open(t), check, mux)
	var mounts []string
	for _, mount := range mux.Mounts {
		path := mount.Pattern
		if _, after, method := strings.Cut(path, " "); method {
			path = after
		}
		if path == core.LiveSocketPatternForTest {
			mounts = append(mounts, mount.Pattern)
		}
	}
	if len(mounts) != 1 {
		t.Fatalf("register mounted %d patterns at %s (%v), want one", len(mounts), core.LiveSocketPatternForTest, mounts)
	}
	opened := process.Clock.Now()
	client := testserver.OpenLiveSocketAt(t, gws.DefaultDialer, process.WsURL(core.LiveSocketPatternForTest+"?"+contracts.LiveSocketWebBuildParam+"=dev"), apitest.WithBearer("agent-token")).Read()
	socket := testwait.Until(t, "the live socket mounted at "+mounts[0]+" to register", func() (*core.LiveSocketForTest, bool) {
		open := core.LiveSocketSetAllForTest(api.ServerLiveSocketsForTest(process.Served))
		if len(open) != 1 {
			return nil, false
		}
		return open[0], true
	})
	resolved, carried := core.LiveSocketCtxForTest(socket).Value(requestkit.LiveUpgradeResolvedKeyForTest{}).(chan struct{})
	if !carried || !apitest.Ended(resolved) {
		t.Fatalf("the live socket mounted at %q opened with its upgrade's resolution never signalled (signal carried: %t): its checks never start", mounts[0], carried)
	}
	apitest.AwaitArmedAt(t, process.Clock, "the first check of the live socket mounted at "+mounts[0], opened.Add(check))
	_ = client.Conn.Close()
}
