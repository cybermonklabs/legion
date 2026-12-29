//go:build unix

package testnats

import (
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/goroutinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func AwaitStreamDeleteCleanups(t testing.TB) {
	t.Helper()
	starters := requireKnownServer(t).streamCleanups
	testwait.Until(t, "no goroutine of a nats-server stream delete to be running", func() (int, bool) {
		running, hasServerFrame := streamDeleteCleanups(goroutinetest.Traces(), starters)
		if !hasServerFrame {
			t.Fatalf("the goroutines of this process hold no frame of nats-server (%s), so they cannot show a stream delete's", serverFrame)
		}
		return running, running == 0
	})
}

func streamDeleteCleanups(traces, starters []string) (running int, hasServerFrame bool) {
	for _, trace := range traces {
		hasServerFrame = hasServerFrame || strings.Contains(trace, serverFrame)
		if slices.ContainsFunc(starters, func(starter string) bool {
			return strings.Contains(trace, "created by "+serverFrame+starter+" in goroutine ")
		}) {
			running++
		}
	}
	return running, hasServerFrame
}
