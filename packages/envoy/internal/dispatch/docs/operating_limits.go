package docs

import "github.com/sjawhar/envoy/oplimit"

var _ = oplimit.Declare(
	oplimit.Count("RoomsPoolSize", RoomsPoolSize, "Maximum number of connections in the pool that loads documents into rooms."),
	oplimit.Count("RoomAppendsPoolSize", RoomAppendsPoolSize, "Maximum number of connections in the pool that saves document edits from browsers."),
	oplimit.Count("CompactionPoolSize", CompactionPoolSize, "Maximum number of connections in the pool that reads and writes documents during compaction."),
)
