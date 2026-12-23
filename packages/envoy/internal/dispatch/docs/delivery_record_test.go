package docs

// The class recorder of the commit classification tests (commit_classification_test.go) has two
// bodies with one API: this file, the head's, and
// testdata/child-base/delivery_record_test.go.base, which a run of the head's shared tests on
// the base tree copies in place of this file. This one records each delivery from the hook every
// drain hands each entry to (commitHooks.afterClassDelivered), with the entry's commit note, and
// the class each delivery queued from the hook queueUpdateClass runs (OnClassQueuedForTest), and
// answers whether each load's room has classified every commit it took (recordedLoad.classified). A
// replay takes no position here (replayTakesAPosition). The room's tree read
// (classifiedRoom.liveTree) has a body in each file too, since the two trees' Service.liveTree
// take different arguments.

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// replayTakesAPosition says whether this tree gives a replay - an entry of the room's log that
// commits nothing of the document's state (streamEntry.replay) - a commit position. The head's
// commit note counts noted commits, and ygo notes no replay, so a replay is delivered at position
// 0 (roomRendering.takeEntries).
const replayTakesAPosition = false

// recordDeliveries records every delivery of artifactID's rooms on service from now on, and each of
// their loads, by wrapping service.srv.OnLoadDocument as recordClasses does
// (room_behind_head_test.go), and the class each delivery queued. It must be called before the
// room loads, and before any other room of service loads while the wrapper is set, since ygo reads
// the hook as it loads a room. Each recorded load's stream is closed, and the hooks cleared, when
// the test ends.
func recordDeliveries(t testing.TB, service *Service, artifactID string) *deliveryRecord {
	t.Helper()
	if service.srv.GetDoc(artifactID) != nil {
		t.Fatalf("record the deliveries of %s before its room loads: a room of it is resident already", artifactID)
	}
	record := &deliveryRecord{}
	load := service.srv.OnLoadDocument
	service.srv.OnLoadDocument = func(ctx context.Context, room string, doc *crdt.Doc) error {
		if room != artifactID {
			return load(ctx, room, doc)
		}
		// A load ygo was handed the admission's document for holds no state on its record for the
		// hook to decode, and the history's size it read (readRoom).
		handed := false
		if value, ok := service.roomLoads.Load(room); ok {
			pending := value.(*roomLoad)
			pending.mu.Lock()
			handed = pending.state == nil && pending.size > 0
			pending.mu.Unlock()
		}
		bootstrap := doc.OpenUpdateLog()
		err := load(ctx, room, doc)
		_, made := bootstrap.Drain()
		bootstrap.Close()
		if err != nil {
			return err
		}
		var cursor *roomCursor
		if instance := service.instanceOf(doc); instance != nil {
			cursor = &instance.cursor
		}
		loaded := recordedLoad{
			instance:  cursor,
			state:     crdt.EncodeStateAsUpdateV1(doc, nil),
			bootstrap: cloneLoggedUpdates(made),
			handed:    handed,
			stream:    doc.OpenUpdateLog(),
			// The room's own deliver and log, which allClassified reads without waiting for a
			// drain; a room with no rendering state has no drain to wait for.
			classified: func() bool {
				rendering := service.renderingOf(doc)
				return rendering == nil || rendering.allClassified()
			},
		}
		record.mu.Lock()
		record.loaded = append(record.loaded, loaded)
		record.mu.Unlock()
		return nil
	}
	// Called under the room's deliver, for each entry a drain hands over, before the room's
	// classifier queues its class: what it records is the note's, the class the commit got under
	// the document's lock, and the queue hook below fills in the class the delivery queued.
	delivered := func(room string, cursor *roomCursor, seq uint64, logged crdt.LoggedUpdate, note *commitNote) {
		if room != artifactID {
			return
		}
		delivery := deliveredClass{instance: cursor, seq: seq, logged: cloneLoggedUpdate(logged), asks: []string{}}
		if note != nil {
			delivery.contentChanged = note.contentChanged
			delivery.asks = sortedIDs(note.asks)
			delivery.verdict = note.verdict.String()
			raw, err := json.Marshal(note)
			if err != nil {
				t.Errorf("encode the commit note of the delivery at position %d: %v", seq, err)
			}
			delivery.note = raw
		}
		record.deliver(delivery)
	}
	service.commitHooks.afterClassDelivered.Store(&delivered)
	service.OnClassQueuedForTest(func(room string, cursor *roomCursor, seq uint64, contentChanged, stored bool) {
		if room != artifactID {
			return
		}
		record.queued(cursor, seq, queuedClassFlags{contentChanged: contentChanged, stored: stored})
	})
	testcleanup.Add(t, func() {
		service.commitHooks.afterClassDelivered.Store(nil)
		service.OnClassQueuedForTest(nil)
		for _, loaded := range record.loads() {
			loaded.stream.Close()
		}
	})
	return record
}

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
