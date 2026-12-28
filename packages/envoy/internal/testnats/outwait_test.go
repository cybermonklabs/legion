package testnats

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// The save stays held for three seconds after the stop has begun to wait. The stop may return only after it ends.
func TestAStopReturnsOnlyAfterTheSaveHasEnded(t *testing.T) {
	for _, row := range []struct {
		name string
		stop func(*testing.T, *Server)
	}{
		{"a stop", func(t *testing.T, server *Server) { server.Stop(t) }},
		{"a stop in cleanup", func(t *testing.T, server *Server) { stopInCleanup(t, []*Server{server}) }},
		{"a lame duck", func(t *testing.T, server *Server) {
			if err := server.LameDuck(); err != nil {
				t.Error(err)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			server, url := Start(t)
			release := holdConsumerSaves(t, server, Connect(t, url), 1)
			returned := make(chan struct{})
			go func() {
				defer close(returned)
				row.stop(t, server)
			}()
			requireWaiting(t, "awaitConsumerSaves", returned, "OUTWAIT the stop returned before it was seen to wait")
			select {
			case <-returned:
				t.Fatal("OUTWAIT the stop returned while the save was still held")
			case <-time.After(3 * time.Second):
			}
			ended := time.Now()
			release()
			testwait.Receive(t, "the stop to return after the save", returned)
			t.Logf("OUTWAIT the stop returned within %s of the save's release", time.Since(ended).Round(time.Millisecond))
		})
	}
}
