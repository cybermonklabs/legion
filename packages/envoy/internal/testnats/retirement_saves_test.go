//go:build unix

package testnats

import (
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheRetirementOfAnAbandonedLaunchWaitsForAConsumerSaveThatHadBegun(t *testing.T) {
	server := newServerIn(t, "", "", []string{"-js"}, nil)
	launch := server.begin(t, boundOf(t))
	server.finish(t, launch)
	release := holdConsumerSaves(t, server, Connect(t, server.URL()), 1)
	launch.transferred = false
	launch.abandon()
	server.mu.Lock()
	retiring := server.retiring
	server.mu.Unlock()
	requireWaiting(t, "awaitConsumerSaves", retiring.down, "the retirement ended, and so freed the server's directory, while the server still saved a consumer's state")
	release()
	testwait.Receive(t, "the retirement to end after the save", retiring.down)
}
