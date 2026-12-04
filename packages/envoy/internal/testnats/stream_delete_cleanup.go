//go:build unix

package testnats

import (
	"bytes"
	"runtime"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// streamDeleteCleanup is how a goroutine dump names a goroutine that a stream delete of
// nats-server v2.15.1 starts (stream.stop with its delete flag, server/stream.go:8926-8931): it
// removes the account's streams directory and then the account's directory, each only when it is
// empty, so only when the deleted stream was the account's last.
const streamDeleteCleanup = "created by github.com/nats-io/nats-server/v2/server.(*stream).stop in goroutine "

// serverFrame is in the stack of every goroutine of nats-server, which a process that runs a
// server holds.
const serverFrame = "github.com/nats-io/nats-server/v2/server."

// AwaitStreamDeleteCleanups waits until no goroutine that a stream delete started in this process
// is running, so that the next create of a stream, in an account whose last stream the test
// deleted, finds the account's directories where it makes them. A create that comes while that
// goroutine runs can lose the account's streams directory between making it and making its own
// stream's directory in it, and nats-server answers it "error creating store for stream"
// (err_code 10049, server/jetstream_api.go:1630-1636).
//
// No API says when the goroutine has run, and the store cannot show it either: the goroutine
// leaves a directory that is not empty where it is. Every server of this package runs in this
// process, so the process's own goroutines show it. The wait is on every server's deletes, each of
// which ends after two removals of a directory. It fails t when the dump holds no goroutine of
// nats-server at all, so a server whose function names changed cannot pass for one with no delete
// running. nats-server v2.15.3 starts no such goroutine (nats-io/nats-server 68144dbd65), and there
// the wait ends at its first read.
func AwaitStreamDeleteCleanups(t testing.TB) {
	t.Helper()
	awaitStreamDeleteCleanups(t, allGoroutines)
}

// awaitStreamDeleteCleanups is AwaitStreamDeleteCleanups on the goroutine dumps dump reads.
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

// streamDeleteCleanups reads a goroutine dump (runtime.Stack of every goroutine): running is how
// many goroutines a stream delete started are in it, and hasServerFrame whether any goroutine of
// nats-server is in it at all.
func streamDeleteCleanups(dump []byte) (running int, hasServerFrame bool) {
	return bytes.Count(dump, []byte(streamDeleteCleanup)), bytes.Contains(dump, []byte(serverFrame))
}

// allGoroutines is the stack of every goroutine of this process (runtime.Stack), whole.
func allGoroutines() []byte {
	buf := make([]byte, 1<<20)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			return buf[:n]
		}
		buf = make([]byte, 2*len(buf))
	}
}
