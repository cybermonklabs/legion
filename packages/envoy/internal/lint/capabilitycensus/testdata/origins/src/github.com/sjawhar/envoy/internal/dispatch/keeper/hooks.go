package keeper

import (
	"context"
	"sync/atomic"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/provider/websocket"
)

// Transacted returns what the literal it gives TransactE answers, a refusal the literal makes
// itself: the literal is walked, so the refusal counts beneath Transacted, never again at a sink.
func Transacted(id string) error {
	doc := &crdt.Doc{}
	return doc.TransactE(func(*crdt.Transaction) error {
		if id == "" {
			return ErrGone
		}
		return nil
	})
}

// gate is the function SetGate stores.
type gate func(id string) error

// held is the gate Gated calls, a sync/atomic Pointer SetGate stores the address of.
var held atomic.Pointer[gate]

// SetGate stores g as the gate Gated calls.
func SetGate(g gate) { held.Store(&g) }

// Loaded is the gate the api stores: load's refusal.
func Loaded(id string) error {
	_, err := load(id)
	return err
}

// Gated calls the gate SetGate stored, read through the Pointer's Load.
func Gated(id string) error {
	if g := held.Load(); g != nil {
		return (*g)(id)
	}
	return nil
}

// rooms is the room server whose hooks Hooked's Apply runs.
var rooms = newRooms()

func newRooms() *websocket.Server {
	server := websocket.NewServerWithPersistence(loader{})
	server.OnInject = refuseInject
	server.OnLoadDocument = loadedDocument
	return server
}

// loader is the persistence adapter the room server loads through.
type loader struct{}

// LoadDoc answers load's refusal of room.
func (loader) LoadDoc(room string) ([]byte, error) {
	_, err := load(room)
	return nil, err
}

// refuseInject refuses an inject into a room with no name.
func refuseInject(_ context.Context, info websocket.InjectInfo) error {
	if info.Room == "" {
		return &BadPointerError{At: info.Room}
	}
	return nil
}

// loadedDocument answers load's refusal of the room.
func loadedDocument(_ context.Context, room string, _ *crdt.Doc) error {
	_, err := load(room)
	return err
}

// Hooked applies nothing to id's room: its error is what the hooks the room server holds answer.
func Hooked(id string) error {
	return rooms.Apply(context.Background(), id, func(*crdt.Doc, func(func(*crdt.Transaction))) {})
}
