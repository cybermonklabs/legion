//go:build !infra7452base

package docs

// The class recorder of the commit classification tests (commit_classification_test.go) has two
// bodies with one API: this file, the default, and delivery_record_base_test.go, which a run of the
// head's tests on the base tree takes with -tags infra7452base. This one is the head's: it records
// each delivery from the hook every drain hands each entry to (commitHooks.afterClassDelivered),
// with the entry's commit note, and the class each delivery queued from the hook queueUpdateClass
// runs (OnClassQueuedForTest). A replay takes no position here (replayTakesAPosition).

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/testcleanup"
)

// replayTakesAPosition says whether this tree gives a replay - an entry of the room's log that
// commits nothing of the document's state (streamEntry.replay) - a commit position. The head's
// commit note counts noted commits, and ygo notes no replay, so a replay is delivered at position
// 0 (renderedReplica.takeLocked).
const replayTakesAPosition = false

// queuedClassFlags is the class one delivery queued, as the head's queue hook reports it
// (OnClassQueuedForTest): whether it changed the content, and whether it was queued already stored.
type queuedClassFlags struct{ contentChanged, stored bool }

// deliveredClass is one delivery, copied at the moment it happened.
type deliveredClass struct {
	// instance is the room instance's *roomCursor.
	instance any
	// seq is the delivery's commit position by this tree's rule (replayTakesAPosition); 0 for the
	// delivery of a replay that takes no position.
	seq uint64
	// logged is the delivered entry: Update, Parked and Origin copied (the byte slices cloned), and
	// Note as the log held it.
	logged crdt.LoggedUpdate
	// contentChanged is the queued class's where the delivery queued one, and otherwise its commit
	// note's.
	contentChanged bool
	// asks are the sorted ask block ids of the state the commit left, as its commit note read them
	// under the document's lock; empty for a replay.
	asks []string
	// verdict is the commit's schema verdict: "inside", "outside" or "unknown".
	verdict string
	// queued is the class the delivery queued, at the head (OnClassQueuedForTest); nil at the base.
	queued *queuedClassFlags
	// note is the commit note's JSON at the head; nil at the base and for a replay.
	note []byte
}

// recordedLoad is one room instance's load as the wrapper of service.srv.OnLoadDocument saw it.
type recordedLoad struct {
	// instance is the room instance's *roomCursor.
	instance any
	// state is the room's document, encoded once the wrapped load returned.
	state []byte
	// bootstrap are the entries of an update log the wrapper opened before the wrapped load and
	// closed once it returned: the commits the load made inside itself.
	bootstrap []crdt.LoggedUpdate
	// stream is the test's own update log, opened on the document once the wrapped load returned,
	// which the test drains itself (commitStream).
	stream *crdt.UpdateLog
}

// deliveryRecord is what recordDeliveries saw, guarded by mu: each delivery in delivery order, and
// each load of the room in load order.
type deliveryRecord struct {
	mu        sync.Mutex
	delivered []deliveredClass
	loaded    []recordedLoad
}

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
			stream:    doc.OpenUpdateLog(),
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
	service.OnClassQueuedForTest(func(room string, cursor any, seq uint64, contentChanged, stored bool) {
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

// deliver records one delivery.
func (r *deliveryRecord) deliver(delivered deliveredClass) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.delivered = append(r.delivered, delivered)
}

// queued records the class a delivery queued, on the latest delivery of its room instance at its
// position: the delivery hook ran before the classifier queued it. Its contentChanged is then the
// queued class's.
func (r *deliveryRecord) queued(instance any, seq uint64, flags queuedClassFlags) {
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

// deliveries is a copy of every delivery recorded so far, in delivery order.
func (r *deliveryRecord) deliveries() []deliveredClass {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.delivered)
}

// loads is every load of the room recorded so far, in load order.
func (r *deliveryRecord) loads() []recordedLoad {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.loaded)
}
