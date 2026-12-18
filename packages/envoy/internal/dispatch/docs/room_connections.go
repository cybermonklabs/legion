package docs

import (
	"iter"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// roomConnection is one document socket registered on a room's record (registerConnectionLocked).
// The readers that decide presence - the awareness relay (holdsRoomForReaders), the record's
// unused check and its handover, Shutdown's resident flag - read every connection, admitted or
// joined, a follower's too. The readers that decide who wrote what - the credit of an edit
// (connectedCreditLocked, soleConnectedActor), the share answer (connectedActors), the composers
// a mark's author holds open (connectedMarkAuthors, recordMarkAuthorDeparture) - read the
// record's authors (roomState.authors), which pass over a follower, which writes nothing; a plain
// read-only socket keeps its credit. The editor count alone reads joined (editing).
type roomConnection struct {
	actor model.Actor
	// follows marks a follower's socket (ServeFollowHTTP).
	follows bool
	// writable is the write access authorize admitted the socket with (ConnectionConfig.ReadOnly
	// false), which a follower never has.
	writable bool
	// answeredReadOnly is whether the socket's latest token answer was read-only
	// (authorizeSchemaVersion); false before it sends any token.
	answeredReadOnly bool
	// joined holds from the provider's join hook to its leave hook (onPeerJoin, onPeerLeave):
	// the socket is a peer of the room, which an admitted socket whose load, peer cap or upgrade
	// failed never was.
	joined bool
}

// editing is whether the connection is an editing socket, which the editor count counts: it has
// joined the room, was admitted writable, its latest token answer was not read-only, and it does
// not follow.
func (c roomConnection) editing() bool {
	return c.joined && c.writable && !c.answeredReadOnly && !c.follows
}

// authors is the actor of each connection registered on the record that may author: every one but
// a follower's, which writes nothing (roomConnection). An actor with several such connections is
// yielded once for each. The caller holds state.mu.
func (state *roomState) authors() iter.Seq[model.Actor] {
	return func(yield func(model.Actor) bool) {
		for _, connection := range state.connected {
			if !connection.follows && !yield(connection.actor) {
				return
			}
		}
	}
}

// editors is the actor of each editing connection registered on the record
// (roomConnection.editing), once for each such connection. The caller holds state.mu.
func (state *roomState) editors() iter.Seq[model.Actor] {
	return func(yield func(model.Actor) bool) {
		for _, connection := range state.connected {
			if connection.editing() && !yield(connection.actor) {
				return
			}
		}
	}
}
