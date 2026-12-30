package docs

import (
	"testing"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/testwait"
)

func (s *Service) roomLoadedHere(room string) bool {
	s.roomSlots.mu.Lock()
	defer s.roomSlots.mu.Unlock()
	return len(s.roomSlots.rooms[room].loads) > 0
}

func TestSocketAdmissionKeepsItsPreloadWhileAnEarlierUnloadIsCounted(t *testing.T) {
	t.Parallel()
	service, id := newTestService(t)
	seedServiceText(t, service, id, "First.\n\nSecond.\n")
	closeDocumentRoom(t, service, id)
	previous := service.roomLoaded(id)
	defer service.roomUnloaded(id, previous)
	if service.srv.GetDoc(id) != nil || !service.roomLoadedHere(id) {
		t.Fatal("the fixture must retain an earlier load's accounting without a resident room")
	}
	type observation struct {
		held, resident bool
	}
	observed := make(chan observation, 1)
	service.afterSocketPreload = func(room string, _ *persistence.LoadResult) {
		if room == id {
			_, held := service.preloads.Load(room)
			observed <- observation{held: held, resident: service.srv.GetDoc(room) != nil}
		}
	}
	withdraw, _, err := service.admitDocument(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	defer withdraw()
	got := testwait.Receive(t, "the admission's preload decision", observed)
	if !got.held || got.resident {
		t.Fatalf("preload held=%t resident=%t; an earlier unload's accounting suppressed the cold preload", got.held, got.resident)
	}
}

func TestSocketAdmissionHandsItsDecodedDocumentToTheRoom(t *testing.T) {
	t.Parallel()
	service, id := newTestService(t)
	seedServiceText(t, service, id, "First.\n\nSecond.\n")
	closeDocumentRoom(t, service, id)
	type observation struct {
		doc            *crdt.Doc
		held, resident bool
	}
	offered := make(chan observation, 1)
	service.afterSocketPreload = func(room string, _ *persistence.LoadResult) {
		if room != id {
			return
		}
		value, held := service.preloads.Load(room)
		observed := observation{held: held, resident: service.srv.GetDoc(room) != nil}
		if held {
			observed.doc = value.(*preloadedDocument).doc
		}
		offered <- observed
	}
	server := newTestServer(t, service)
	connection := admitSocket(t, server.URL, id, "the first cold socket")
	defer leaveDocument(connection)
	observed := testwait.Receive(t, "the cold admission's preload decision", offered)
	if !observed.held || observed.resident || observed.doc == nil {
		t.Fatalf("preload held=%t resident=%t doc=%p", observed.held, observed.resident, observed.doc)
	}
	if live := service.srv.GetDoc(id); live != observed.doc {
		t.Fatalf("resident=%p admission source=%p; the room decoded twice", live, observed.doc)
	}
}
