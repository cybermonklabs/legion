//go:build unix

package testnats

import (
	"bytes"
	"runtime"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func AwaitStreamDeleteCleanups(t testing.TB) {
	t.Helper()
	buf := make([]byte, 1<<20)
	awaitStreamDeleteCleanups(t, func() []byte {
		for {
			n := runtime.Stack(buf, true)
			if n < len(buf) {
				return buf[:n]
			}
			buf = make([]byte, 2*len(buf))
		}
	})
}

func awaitStreamDeleteCleanups(t testing.TB, dump func() []byte) {
	t.Helper()
	starters := requireKnownServer(t).streamCleanups
	testwait.Until(t, "no goroutine of a nats-server stream delete to be running", func() (int, bool) {
		running, hasServerFrame := streamDeleteCleanups(dump(), starters)
		if !hasServerFrame {
			t.Fatalf("the goroutines of this process hold no frame of nats-server (%s), so they cannot show a stream delete's", serverFrame)
		}
		return running, running == 0
	})
}

func streamDeleteCleanups(dump []byte, starters []string) (running int, hasServerFrame bool) {
	for _, starter := range starters {
		running += bytes.Count(dump, []byte("created by "+serverFrame+starter+" in goroutine "))
	}
	return running, bytes.Contains(dump, []byte(serverFrame))
}
