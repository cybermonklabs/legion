//go:build testhooks

package docs

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const replayTakesAPosition = false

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
			handed:    handed,
			bootstrap: cloneLoggedUpdates(made),
			stream:    doc.OpenUpdateLog(),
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
	delivered := func(room string, cursor *roomCursor, seq uint64, logged crdt.LoggedUpdate, note *commitNote) {
		if room != artifactID {
			return
		}
		delivery := deliveredClass{instance: cursor, seq: seq, logged: cloneLoggedUpdate(logged), asks: []string{}}
		if note != nil {
			delivery.contentChanged = note.contentChanged
			if note.verdict == verdictInsideSchema {
				delivery.asks = sortedIDs(note.asks.ids)
			}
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

func (r *classifiedRoom) liveTree(t *testing.T) (*pmdoc.Node, error) {
	t.Helper()
	return r.service.liveTree(r.live(t))
}
