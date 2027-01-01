//go:build testhooks

package conversations_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type contextBoundSubscription struct{ done chan struct{} }

func (s *contextBoundSubscription) Stop() { <-s.done }

// If this test fails because it is brittle, delete it.
func TestASubscriptionsContextEndsWhenItsSocketEnds(t *testing.T) {
	t.Parallel()
	for name, end := range map[string]func(t *testing.T, rig *testserver.LiveSocketRig, client *testserver.SocketClient){
		"the page closes it": func(t *testing.T, _ *testserver.LiveSocketRig, client *testserver.SocketClient) {
			closing := gws.FormatCloseMessage(gws.CloseGoingAway, "")
			if err := client.Conn.WriteControl(gws.CloseMessage, closing, time.Time{}); err != nil {
				t.Fatalf("the page's close: %v", err)
			}
		},
		"the rotate hook closes it": func(t *testing.T, rig *testserver.LiveSocketRig, _ *testserver.SocketClient) {
			if response := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/live/_test/rotate", nil, "alice"); response.Code != http.StatusOK {
				t.Fatalf("POST /api/v1/live/_test/rotate: status=%d body=%s", response.Code, response.Body.String())
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			started := make(chan *contextBoundSubscription, 1)
			release := make(chan struct{})
			bound := *core.NewLiveKindForTest(core.LiveKindFieldsForTest{Resumes: true, Start: func(ctx context.Context, _ core.LiveStreamerForTest, _ string, _ core.LiveView, _ *core.EventsLiveResume) (core.LiveSubscriptionForTest, *dispatchwire.LiveError) {
				running := &contextBoundSubscription{done: make(chan struct{})}
				go func() {
					defer close(running.done)
					select {
					case <-ctx.Done():
					case <-release:
					}
				}()
				started <- running
				return running, nil
			}})
			rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{TestHooks: true, LiveKinds: map[string]core.LiveKindForTest{access.LiveEventsViewForTest: bound}}, nil)
			testcleanup.Add(t, func() { close(release) })
			client := rig.DialBuild(t, "dev", apitest.AsUser("alice"))
			client.Send(t, testserver.LiveSubscribe("e", testserver.EventsView(), ""))
			testwait.Receive(t, "the events subscription's start", started)

			end(t, rig, client)
			testwait.Until(t, "the socket's handler to return once the socket ended: its subscription's context ends, so its stop returns", func() (map[string]int, bool) {
				running := api.ServerBackgroundForTest(rig.Served).Running()
				return running, running["sockets"] == 0 && running["socket_handlers"] == 0
			})
		})
	}
}
