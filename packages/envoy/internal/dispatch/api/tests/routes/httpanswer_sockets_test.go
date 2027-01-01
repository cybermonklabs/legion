//go:build testhooks

package routes_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/httpanswer"
)

func TestHTTPAnswerDoesNotBoundLiveAndDocumentSockets(t *testing.T) {
	t.Parallel()
	const whole = 60 * time.Millisecond
	rig := testserver.NewDocumentSocketTokenRig(t, time.Hour, nil)
	rig.CreateSpec(t)
	server := httptest.NewServer(httpanswer.Wrap(rig.Server.Config.Handler, httpanswer.Options{Bounds: httpanswer.Bounds{Whole: whole}}))
	defer server.Close()
	for _, path := range []string{"/ws/live?web_build=dev", "/ws/doc/" + rig.ArtifactID} {
		header := http.Header{"Cookie": {rig.Cookie.Name + "=" + rig.Cookie.Value}}
		conn, response, err := gws.DefaultDialer.DialContext(t.Context(), "ws"+strings.TrimPrefix(server.URL, "http")+path, header)
		if response != nil {
			_ = response.Body.Close()
		}
		if err != nil {
			t.Fatalf("upgrade %s: %v", path, err)
		}
		defer func() { _ = conn.Close() }()
		pong := make(chan struct{}, 1)
		conn.SetPongHandler(func(string) error {
			select {
			case pong <- struct{}{}:
			default:
			}
			return nil
		})
		readDone := make(chan error, 1)
		go func() {
			for {
				if _, _, err := conn.ReadMessage(); err != nil {
					readDone <- err
					return
				}
			}
		}()
		elapsed := time.NewTimer(3 * whole)
		select {
		case <-elapsed.C:
		case err := <-readDone:
			elapsed.Stop()
			t.Fatalf("%s closed inside three whole bounds: %v", path, err)
		}
		if err := conn.WriteControl(gws.PingMessage, []byte("still-open"), time.Now().Add(time.Second)); err != nil {
			t.Fatalf("%s after three bounds: %v", path, err)
		}
		expired := time.NewTimer(time.Second)
		select {
		case <-pong:
		case err := <-readDone:
			expired.Stop()
			t.Fatalf("%s failed after three bounds: %v", path, err)
		case <-expired.C:
			t.Fatalf("%s did not answer a ping after three bounds", path)
		}
		expired.Stop()
		_ = conn.Close()
		t.Logf("%s reader joined after close: %v", path, <-readDone)
	}
}
