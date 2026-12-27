//go:build unix

package testnats

import (
	"bytes"
	"runtime"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

const streamDeleteCleanup = "created by github.com/nats-io/nats-server/v2/server.(*fileStore).Delete in goroutine "

const serverFrame = "github.com/nats-io/nats-server/v2/server."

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
	testwait.Until(t, "no goroutine of a nats-server stream delete to be running", func() (int, bool) {
		running, hasServerFrame := streamDeleteCleanups(dump())
		if !hasServerFrame {
			t.Fatalf("the goroutines of this process hold no frame of nats-server (%s), so they cannot show a stream delete's", serverFrame)
		}
		return running, running == 0
	})
}

func streamDeleteCleanups(dump []byte) (running int, hasServerFrame bool) {
	return bytes.Count(dump, []byte(streamDeleteCleanup)), bytes.Contains(dump, []byte(serverFrame))
}
