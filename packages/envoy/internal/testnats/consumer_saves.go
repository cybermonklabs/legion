//go:build unix

package testnats

import (
	"slices"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"

	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// consumerSave starts the name of the function that saves a consumer's state: writeStateLocked in
// nats-server v2.15.4, writeState in v2.10.29.
const consumerSave = "github.com/nats-io/nats-server/v2/server.(*consumerFileStore).writeState"

// saveGrace is how long nats-server v2.15.4's shutdown waits for a save of a consumer's state that runs.
const saveGrace = 100 * time.Millisecond

// awaitConsumerSaves returns once each save of a consumer's state that a server's shutdown left running has
// ended. shutdown is how long that shutdown took. v2.15.4 leaves the save of a consumer that it still had
// running only after saveGrace, and v2.10.29 may leave one at once. The look at every goroutine stops the
// whole program, so it is made only then. It is not made for the save of a consumer deleted just before the
// stop: that one can still run, but its directory is gone and it makes no other. The saves are followed by
// goroutine, since the other servers of this program go on saving.
func awaitConsumerSaves(shutdown time.Duration) {
	if shutdown < saveGrace && natsserver.VERSION != "2.10.29" {
		return
	}
	for saving := goroutinetest.Running(consumerSave); len(saving) > 0; {
		time.Sleep(testwait.Poll)
		still := goroutinetest.Running(consumerSave)
		saving = slices.DeleteFunc(saving, func(id uint64) bool { return !slices.Contains(still, id) })
	}
}
