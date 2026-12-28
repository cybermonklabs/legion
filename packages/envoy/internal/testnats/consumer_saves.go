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

const serverFrame = "github.com/nats-io/nats-server/v2/server."

type lateWrites struct {
	consumerSave   string
	streamCleanups []string
	savesAtOnce    bool
}

var knownServers = map[string]lateWrites{
	"2.10.29": {
		consumerSave:   "(*consumerFileStore).writeState",
		streamCleanups: []string{"(*fileStore).Delete", "(*stream).stop"},
		savesAtOnce:    true,
	},
	"2.15.3": {
		consumerSave:   "(*consumerFileStore).writeState",
		streamCleanups: []string{"(*fileStore).Delete"},
	},
	"2.15.4": {
		consumerSave:   "(*consumerFileStore).writeState",
		streamCleanups: []string{"(*fileStore).Delete"},
	},
}

const controlTests = "dispatch://INFRA-8440/artifact/stop-saves-control-tests-tar-gz"

func requireKnownServer(t testing.TB) lateWrites {
	t.Helper()
	known, ok := knownServers[natsserver.VERSION]
	if !ok {
		t.Fatalf("testnats does not know how nats-server %s names the functions that write in its store directory after a stop or a stream's delete: "+
			"read server/filestore.go and server/stream.go of that version for the function that saves a consumer's state ((*consumerFileStore).writeStateLocked in 2.15.4), "+
			"for each that starts the removal of a deleted stream ((*fileStore).Delete in 2.15.4), and for whether the shutdown can leave a save running at once (savesAtOnce: "+
			"it can in 2.10.29, and in 2.15.4 only after a wait of 100 ms), add the version to knownServers in packages/envoy/internal/testnats/consumer_saves.go, "+
			"and run the control tests of %s, which show whether the names still find their goroutines", natsserver.VERSION, controlTests)
	}
	return known
}

const saveGrace = 100 * time.Millisecond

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
