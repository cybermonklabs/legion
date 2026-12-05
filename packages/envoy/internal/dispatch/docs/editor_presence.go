package docs

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// Editor presence is how every envoy-dispatch process learns how many people edit a document on
// any of them (plan section 1, items 1 to 3): each process writes, for each room it holds, one
// document_room_editors row for each distinct actor holding an editing socket there, and
// EditorCount reads the rows of every process.
const (
	// editorHeartbeat is how often the presence writer stamps seen_at on every row of this
	// process.
	editorHeartbeat = 5 * time.Second
	// editorLiveWindow is how fresh a row's seen_at must be for EditorCount to count it, and how
	// often the presence writer writes every room's whole set again, which repairs a row the
	// database lost.
	editorLiveWindow = 15 * time.Second
	// editorPruneAge is how old a row's seen_at must be, whichever process wrote it, before the
	// presence writer deletes it: what a process killed without its Shutdown left behind.
	editorPruneAge = 10 * time.Minute
)

// EditorCount is how many people edit artifactID's document on any process. It is nil, not
// known, while any server_processes row whose heartbeat is within processes.LiveWindow of the
// database's now() has room_editors = 0, a process of an earlier build that reports no editors;
// else count(distinct (actor_kind, actor_id)) over the document's document_room_editors rows
// whose seen_at is within editorLiveWindow of now(). It is one query.
//
// This stand-in answers -1 until the presence writer and the count are built.
func (s *Service) EditorCount(ctx context.Context, artifactID string) (*int, error) {
	return new(-1), nil
}

// roomEditors is the set the presence writer writes for room on this process: the distinct
// actors of the sockets that have joined the room (the provider's OnPeerJoin), are admitted
// writable (authorize) and whose latest token answer was not read-only, and that do not follow.
//
// This stand-in answers every actor registered on the room, as soon as authorize registered it.
func (s *Service) roomEditors(room string) []model.Actor {
	return s.connectedActors(room)
}
