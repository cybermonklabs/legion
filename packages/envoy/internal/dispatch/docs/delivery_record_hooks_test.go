//go:build testhooks

package docs

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/testcleanup"
)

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
