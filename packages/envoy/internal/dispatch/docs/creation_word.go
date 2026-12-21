package docs

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/creationhold"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A document socket's admission reads the creation hold beside the live fleet (authorize) and
// keeps it, as the socket's viewer is shown it (creationhold.Hold.For), on the socket's
// schemaAdmission: the admission's word on creation, which the answer to the socket's token hands
// ygo to write right after Authenticated, in one write series with it
// (websocket.ConnectionConfig.AuthenticatedStateless). ygo can send a room's broadcast to a peer
// before its Authenticated, and another peer's BroadcastStateless reaches a page as a plain
// Stateless message, so the page takes the word only from the frame right after Authenticated, and
// no write of the room trusts the word: the apply check and the parking path read the hold for
// each frame. The re-check closes a socket whose word no longer holds (recheckSchemaAdmissions).

// creationWord is the payload of the Stateless message that carries the admission's word on
// creation: contracts.DocumentCreationMessagePrefix and shown's tagged form.
func creationWord(shown creationhold.Shown) string {
	// A Shown always marshals: its fields are strings, booleans and integers.
	payload, _ := json.Marshal(shown)
	return contracts.DocumentCreationMessagePrefix + string(payload)
}

// viewerOf is the projects a socket's person sees, as the API resolved them
// (api.seenDocumentSocket), or none where nothing resolved them: a socket served by ServeHTTP, or
// one whose person's projects could not be read.
func viewerOf(viewer *model.Viewer) model.Viewer {
	if viewer == nil {
		return model.Viewer{}
	}
	return *viewer
}

// readCreationHold reads the creation hold through q, a pool, with this release's schema version,
// at the service's clock, failing the read a test armed (creationHoldFailAt).
func (s *Service) readCreationHold(ctx context.Context, q store.Queryer) (creationhold.Hold, error) {
	return creationhold.ReadFailing(ctx, q, pmdoc.SchemaVersion(), s.clock.Now(), s.creationHoldFailAt())
}

// readCreationHoldOnRooms reads the creation hold on the rooms pool, where a room's own writes go
// (PgVersioned.RaiseReadFloor), so a room's check waits for no connection of the shared pool.
func (s *Service) readCreationHoldOnRooms(ctx context.Context) (creationhold.Hold, error) {
	rooms, err := s.store.Pool.Rooms()
	if err != nil {
		return creationhold.Hold{}, fmt.Errorf("%w: %w", creationhold.ErrUnread, err)
	}
	return s.readCreationHold(ctx, rooms)
}
