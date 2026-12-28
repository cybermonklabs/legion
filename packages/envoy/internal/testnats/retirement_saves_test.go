//go:build unix

package testnats

import (
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheRetirementOfAnAbandonedLaunchWaitsForAConsumerSaveThatHadBegun(t *testing.T) {
	server := newServerIn(t, "", "", []string{"-js"}, nil)
	launch := server.begin(t, boundOf(t))
	if err := awaitStart(t, launch.end, launch.returned, launch.failed); err != nil {
		t.Fatal(err)
	}
	if err := awaitReady(t, launch.end, launch.srv, server.log); err != nil {
		t.Fatal(err)
	}
	release := holdConsumerSaves(t, server, Connect(t, launch.srv.ClientURL()), 1)
	launch.abandon()
	server.mu.Lock()
	retiring := server.retiring
	server.mu.Unlock()
	requireWaiting(t, "awaitConsumerSaves", retiring.down, "the retirement ended, and so freed the server's directory, while the server still saved a consumer's state")
	release()
	testwait.Receive(t, "the retirement to end after the save", retiring.down)
}
