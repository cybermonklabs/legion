//go:build !infra7452base

package docs

// The class recorder of the commit classification tests (commit_classification_test.go) has two
// bodies with one API: this file, the default, and delivery_record_base_test.go, which a run of the
// head's tests on the base tree takes with -tags infra7452base. Both hold the base's recorder
// today: it wraps the room's drainClassifier, so the tests build and run on a tree that has no
// commit note of its own. The commit that hands each delivery to a test hook of the head's rewrites
// this file alone, and gives a replay no position (replayTakesAPosition).

import (
	"context"
	"slices"
	"sync"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/testcleanup"
)

// replayTakesAPosition says whether this tree gives a replay - an entry of the room's log that
// commits nothing of the document's state (streamEntry.replay) - a commit position. The base's
// replica moves its seq for every entry it takes, a replay included (renderedReplica.takeLocked).
const replayTakesAPosition = true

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
	// contentChanged is the queued class's where the head queued one, and otherwise the
	// classifier's argument; at the base always the classifier's argument.
	contentChanged bool
	// asks are the sorted ask block ids of the state the commit left. At the base they are the
	// classifier's asks when the commit changed the markdown, and otherwise askBlockIDs over the
	// replica's own document, read under the replica's lock.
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
// (room_behind_head_test.go). It must be called before the room loads, and before any other room
// of service loads while the wrapper is set, since ygo reads the hook as it loads a room. Each
// recorded load's stream is closed when the test ends.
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
		replica := service.replicaOf(doc)
		if replica == nil {
			return nil
		}
		// The load set the classifier before ygo hands the room to anyone, and nothing has
		// drained the room's log yet, so the swap is the first thing any drain sees.
		replica.mu.Lock()
		defer replica.mu.Unlock()
		classify := replica.classify
		replica.classify = func(logged crdt.LoggedUpdate, seq uint64, contentChanged bool, asks func() map[string]struct{}) (bool, bool, bool) {
			// Called by the drain under the replica's lock, where the replica holds the state this
			// commit left and the verdict its rendering recorded (renderedReplica.takeLocked).
			var ids map[string]struct{}
			switch {
			case contentChanged && asks != nil:
				ids = asks()
			case !contentChanged && replica.doc != nil:
				if valid, err := treeOfUnshared(replica.doc); err == nil {
					ids = askBlockIDs(valid.Node())
				}
			}
			record.deliver(deliveredClass{
				instance:       cursor,
				seq:            seq,
				logged:         cloneLoggedUpdate(logged),
				contentChanged: contentChanged,
				asks:           sortedIDs(ids),
				verdict:        verdictName(schemaVerdict(replica.verdict.Load())),
			})
			if classify == nil {
				return false, false, false
			}
			return classify(logged, seq, contentChanged, asks)
		}
		return nil
	}
	testcleanup.Add(t, func() {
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
