//go:build unix

package testnats

import (
	"slices"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"

	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// serverFrame starts the name of each nats-server function in a goroutine's stack.
const serverFrame = "github.com/nats-io/nats-server/v2/server."

// lateWrites names, for one nats-server version, the functions whose goroutines can still change its store
// directory after the shutdown, or after the delete of a stream, has returned.
type lateWrites struct {
	consumerSave   string   // starts the name of the function that saves a consumer's state
	streamCleanups []string // each starts a goroutine that removes a deleted stream's directories
	savesAtOnce    bool     // the shutdown can leave a save running without a wait of saveGrace
}

// knownServers holds each nats-server version in whose filestore.go and stream.go somebody has read these names.
// v2.15.4 saves in writeStateLocked, whose name consumerSave starts too.
var knownServers = map[string]lateWrites{
	"2.10.29": {
		consumerSave:   "(*consumerFileStore).writeState",
		streamCleanups: []string{"(*fileStore).Delete", "(*stream).stop"},
		savesAtOnce:    true,
	},
	"2.15.4": {
		consumerSave:   "(*consumerFileStore).writeState",
		streamCleanups: []string{"(*fileStore).Delete"},
	},
}

const controlTests = "dispatch://INFRA-8440/artifact/stop-saves-control-tests-tar-gz"

// requireKnownServer fails the test on a nats-server version that knownServers lacks. A wait for a function that
// the version no longer has finds nothing and returns at once, and nobody would notice.
func requireKnownServer(t testing.TB) lateWrites {
	t.Helper()
	known, ok := knownServers[natsserver.VERSION]
	if !ok {
		t.Fatalf("testnats does not know how nats-server %s names the functions that write in its store directory after a stop or a stream's delete: "+
			"read server/filestore.go and server/stream.go of that version for the function that saves a consumer's state ((*consumerFileStore).writeStateLocked in 2.15.4) "+
			"and for each that starts the removal of a deleted stream ((*fileStore).Delete in 2.15.4), add the version to knownServers in packages/envoy/internal/testnats/consumer_saves.go, "+
			"and run the control tests of %s, which show whether the names still find their goroutines", natsserver.VERSION, controlTests)
	}
	return known
}

// saveGrace is how long nats-server v2.15.4's shutdown waits for a save of a consumer's state that runs.
const saveGrace = 100 * time.Millisecond

// awaitConsumerSaves returns once each save of a consumer's state that a server's shutdown left running has
// ended. shutdown is how long that shutdown took. v2.15.4 leaves the save of a consumer that it still had
// running only after saveGrace, and v2.10.29 may leave one at once. The look at every goroutine stops the
// whole program, so it is made only then. It is not made for the save of a consumer deleted just before the
// stop: that one can still run, but its directory is gone and it makes no other. The saves are followed by
// goroutine, since the other servers of this program go on saving.
func awaitConsumerSaves(shutdown time.Duration) {
	server := knownServers[natsserver.VERSION]
	if shutdown < saveGrace && !server.savesAtOnce {
		return
	}
	save := serverFrame + server.consumerSave
	for saving := goroutinetest.Running(save); len(saving) > 0; {
		time.Sleep(testwait.Poll)
		still := goroutinetest.Running(save)
		saving = slices.DeleteFunc(saving, func(id uint64) bool { return !slices.Contains(still, id) })
	}
}
