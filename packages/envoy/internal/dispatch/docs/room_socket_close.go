package docs

import (
	"github.com/sjawhar/envoy/internal/contracts"
)

// Every document socket this process has admitted is held here, from its websocket upgrade until
// its connection closes, so a decision about one room can close the sockets in it: a store that
// will never hold an edit the room has relayed (store_hold.go) closes every socket of that room
// before any of them receives it. A socket is held by its writer, which carries the socket's own
// state (connectionState), so a close reads what that socket presented and chooses its code.

// holdRoomSocket records one socket's writer and answers what its connection's close runs to
// forget it.
func (s *Service) holdRoomSocket(hold *storeHold) (release func()) {
	s.roomSockets.Store(hold, struct{}{})
	return func() { s.roomSockets.Delete(hold) }
}

// cancelRoomSockets closes every admitted socket of room for which cause names an error, by
// cancelling that socket's own context with it: ygo reads the close code off the cause and sends
// the peer that close frame before it closes the connection, and the socket's writer lets that
// frame out ahead of everything it holds. A cause that answers nil leaves its socket open.
func (s *Service) cancelRoomSockets(room string, cause func(*connectionState) error) {
	s.roomSockets.Range(func(key, _ any) bool {
		// holdRoomSocket is the one writer of this map and stores a *storeHold every time.
		hold := key.(*storeHold)
		connection := hold.connection
		if connection == nil || connection.admission == nil || connection.room != room {
			return true
		}
		if err := cause(connection); err != nil {
			connection.admission.cancel(err)
		}
		return true
	})
}

// holdRevoked is the cause the store hold cancels a socket's context with: an error whose
// CloseCode ygo sends. The page's provider reconnects on it, and the reconnect reads the document
// again and is admitted afresh.
type holdRevoked struct{ reason string }

func (h holdRevoked) Error() string { return h.reason }

func (holdRevoked) CloseCode() (int, string) {
	return contracts.DocumentAdmissionRevokedCloseCode, contracts.DocumentAdmissionRevokedCloseReason
}
