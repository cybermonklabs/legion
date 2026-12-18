package docs

// The class recorder of the commit classification tests (commit_classification_test.go) has two
// bodies with one API: this file, the head's, and
// testdata/infra7452base/delivery_record_test.go.base, which a run of the head's shared tests on
// the base tree copies in place of this file. This one records each delivery from the hook every
// drain hands each entry to (commitHooks.afterClassDelivered), with the entry's commit note, and
// the class each delivery queued from the hook queueUpdateClass runs (OnClassQueuedForTest), and
// answers whether each load's room has classified every commit it took (recordedLoad.classified). A
// replay takes no position here (replayTakesAPosition). The room's tree read
// (classifiedRoom.liveTree) has a body in each file too, since the two trees' Service.liveTree
// take different arguments.

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// replayTakesAPosition says whether this tree gives a replay - an entry of the room's log that
// commits nothing of the document's state (streamEntry.replay) - a commit position. The head's
// commit note counts noted commits, and ygo notes no replay, so a replay is delivered at position
// 0 (roomRendering.takeEntries).
const replayTakesAPosition = false

// queued records the class a delivery queued, on the latest delivery of its room instance at its
// position: the delivery hook ran before the classifier queued it. Its contentChanged is then the
// queued class's.
func (r *deliveryRecord) queued(instance *roomCursor, seq uint64, flags queuedClassFlags) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for index := len(r.delivered) - 1; index >= 0; index-- {
		delivery := &r.delivered[index]
		if delivery.instance == instance && delivery.seq == seq && seq != 0 {
			delivery.queued = &flags
			delivery.contentChanged = flags.contentChanged
			return
		}
	}
}

// liveTree reads the tree of the room's resident document (Service.liveTree).
func (r *classifiedRoom) liveTree(t *testing.T) (*pmdoc.Node, error) {
	t.Helper()
	return r.service.liveTree(r.live(t))
}
