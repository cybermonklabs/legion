package docs

import "testing"

// deleteMethod is a writer's name the census holds in a variable, which is no constant.
var deleteMethod = "Delete"

// historyWriters is the census of the store's writers of a document's history. It leaves out
// PruneAfter, which the rule lists, and names AppendSnapshot, which the rule does not.
var historyWriters = map[string]string{ // want `^floorwriters: floorwriters' list of writers names PruneAfter, which historyWriters does not: `
	"AppendRoomFlush":         "a room's batch",
	"AppendUpdatesWithCredit": "a room's updates",
	"AppendParkedUpdate":      "a room's parked bytes",
	"AppendGuardedUpdate":     "a page's guarded bytes",
	"AppendRoomUpdatesTx":     "a room's queued updates in a writer's transaction",
	"AppendUpdateTx":          "a server write's update",
	"RebuildTx":               "a rebuild's seed",
	"AppendUpdate":            "ygo's append",
	"AppendSnapshot":          "a snapshot",   // want `^floorwriters: historyWriters names AppendSnapshot, which floorwriters' list of writers does not: `
	deleteMethod:              "ygo's delete", // want `^floorwriters: an entry of historyWriters whose key the rule cannot read as a string constant$`
}

// TestAWriteInATest calls a writer from a test file, which the rule does not read.
func TestAWriteInATest(t *testing.T) {
	var s Service
	if s.persistence != nil {
		_ = s.persistence.AppendUpdateTx() // allowed: a test file
	}
}
