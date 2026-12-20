// Package docs holds the rooms of the documents and the writes that commit into them.
package docs

import (
	"context"

	"github.com/reearth/ygo/crdt"
)

// server is the rooms' websocket server.
type server struct{}

// Apply runs fn on the live document of room.
func (s *server) Apply(ctx context.Context, room string, fn func(doc *crdt.Doc, transact func(func(*crdt.Transaction)))) error {
	return ctx.Err()
}

// retiringServer is a server whose Apply takes no callback.
type retiringServer struct{}

// Apply retires room.
func (r *retiringServer) Apply(ctx context.Context, room string) error {
	return ctx.Err()
}

// Service writes the documents.
type Service struct {
	srv      *server
	other    *server
	retiring struct{ srv *retiringServer }
	callback func(*crdt.Doc, func(func(*crdt.Transaction)))
}

// settlement settles a room's commits.
type settlement struct{}

// roomRendering renders a room.
type roomRendering struct {
	fn    func(*crdt.Transaction)
	count int
}

// awareness is a room's presence, whose updates commit into no document.
type awareness struct{}

// ApplyUpdate applies a presence update.
func (a *awareness) ApplyUpdate(update []byte, origin any) error { return nil }
