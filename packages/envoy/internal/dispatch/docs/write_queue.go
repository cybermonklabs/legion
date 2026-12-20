package docs

import "time"

// The bounds New hands ygo's server for each browser's document socket: the largest message ygo
// reads from it (maxMessageBytes), the bytes and the frames ygo queues for it before it closes it
// (peerWriteQueueBytes, peerWriteQueueFrames) and the deadline on one write to it
// (peerWriteTimeout). Every ygo name below is the pinned fork's, github.com/cybermonklabs/ygo,
// package provider/websocket unless it names another.

// maxMessageBytes is the most one websocket message a browser sends may carry
// (Server.MaxMessageBytes). gorilla/websocket closes a socket whose message passes it, with 1009,
// on which the pinned @hocuspocus/provider stops reconnecting (DOCUMENT_NEWER_CONTENT_CLOSE_CODE's
// doc, packages/contracts/src/dispatch-api-constants.ts). It is ygo's own default, 64 MiB
// (maxWSMessageBytes, server.go), set here because the budget and the deadline below are reckoned
// from it and must not move if a later pin moves that default.
const maxMessageBytes = 64 << 20

// peerWriteQueueBytes is the bytes of frames ygo may queue for one browser's socket beyond its
// handshake (Server.PeerWriteQueueBytes). A frame offered to a socket whose queued bytes already
// reach it closes the socket, so the frame that crosses it is still queued, and so is the whole
// series an answer to a SyncStep1 is cut into, which is charged as one frame of its bytes would be
// (enqueueLocked, writeSeries, write_budget.go). The handshake's frames are neither refused nor
// charged (writeHandshake), and the writer credits a frame as it takes it off the queue, before
// it writes it (creditLocked). So a reader that keeps reading keeps up whatever its document's
// size, and one that stops holds the budget, what crossed it and the frame being written.
//
// It is 70 MiB, 73,400,320 bytes: the message floor and 6 MiB more. A frame arriving while the
// budget or more waits closes a socket whatever it is doing, so a budget at or under the largest
// frame a room can send one socket would close an honest reader holding one such frame for the
// next, which it could not have avoided. The budget is sized for a frame of one browser's own
// structs: the update ygo relays for another browser's SyncStep2 or Update of the room, which
// under RelayIntegratedOnly is the room's commit of its apply (crdt.ApplyOutcome.Integrated,
// relayed by applySyncUpdate through broadcastUpdate, peer.go). Where the apply's drain of the
// room's pending queue lands nothing, that commit holds the structs the frame integrated and runs
// about as long as the frame, which the floor holds to maxMessageBytes, 67,108,864 bytes, with
// Hocuspocus's framing of the room's name, a document's UUID, and the two message tags under 64
// bytes; an update the server sends through BroadcastUpdate or Apply is held to the same 64 MiB
// (Server.MaxUpdateBytes' default), which ygo's relay of a browser's frame does not check. A
// drain can carry more: the same commit holds every struct the drain landed, which earlier
// applies parked in the queue. A guarded landing's own commit is sent to every peer without that
// size check too (observeGuardedLandings, guarded.go); it holds the guarded structs that landed
// and the ordinary parked structs and deletions the landing unblocked. Ordinary and guarded
// parked structs share Server.MaxPendingItems (maxUpdateItems), a count of items, with a separate
// count of parked delete ranges, not bytes, so neither commit is held under the floor or the budget.
// The 6,291,456 bytes beyond the floor are what a reader may fall behind past one frame of a
// browser's own structs before it is closed; a reader of a document whose frames are far smaller
// may fall nearly the whole budget behind.
//
// ygo logs the close at Warn, "peer queued bytes over budget; closing peer", with the room, the
// path that offered the frame, the socket's queued bytes, this budget, the refused frame and the
// queue's capacity in frames (closeOverBudgetLocked), through Server.Logger, which New sets to
// Deps.Logger.
const peerWriteQueueBytes = 70 << 20

// syncFrameTargetBytes is the size the pinned fork cuts its answer to a SyncStep1 to: Update
// frames of about 64 KiB each, then a SyncStep2 (stateFrameBytes, peer.go;
// EncodeSyncStep2Split, sync/sync.go). A single struct longer than it goes whole, and so can the
// last frame where the room holds parked structs, so it is a target rather than a cap; it is what
// the frames of an ordinary answer come out at, and so what sets how many a queue must hold.
const syncFrameTargetBytes = 64 << 10

// answerStartFrames and answerEndFrames are the frames an answer to a SyncStep1 queues beside its
// Updates: the answer-start message that heads it (Server.StateAnswerStateless, set in New) and
// the SyncStep2 that closes it.
const (
	answerStartFrames = 1
	answerEndFrames   = 1
)

// peerWriteQueueFrames is the frames ygo may queue for one socket whatever their size
// (Server.PeerWriteQueueSize): what peerWriteQueueBytes allows at syncFrameTargetBytes each, and
// an answer's start and end frames beside them. The count, not the budget, closes a socket whose
// answer to a SyncStep1 does not fit in it: ygo checks the budget once for the whole answer, then
// queues the answer's frames one at a time and closes the socket when the queue is full ("peer
// write queue full during direct send; closing peer", writeSeries, write_budget.go). So a socket
// that asks for a room's whole state is closed without its answer where the room holds more than
// about 70 MiB of it, and where it holds less if the answer arrives while the queue holds other
// frames. ygo's default, 512 (defaultPeerWriteQueueSize, server.go), puts that limit at about
// 32 MiB of state. No bound in Dispatch holds a room's state under the limit, so a larger room
// still cannot be answered. What the count costs is the answer it lets through: a socket under the
// budget takes a whole answer of about 70 MiB at the target, even where the answer carries it past
// the budget. Frames offered one at a time reach the budget before they fill the count only where
// they average about the target or more, and the budget then closes the socket at the next one.
//
// No frame count bounds bytes, and no byte budget bounds a queue's length: frames far under the
// target, such as keystrokes relayed into a busy room, fill the count while the budget holds
// little, and the count closes that socket. Either close leaves the browser to reconnect and sync
// again (Server.PeerWriteQueueSize).
const peerWriteQueueFrames = peerWriteQueueBytes/syncFrameTargetBytes + answerStartFrames + answerEndFrames

// slowestReaderBytesASecond is the slowest reader the write queue's bounds are written to keep, in
// bytes a second: one taking a frame of the sync target every 250 ms, 262,144 bytes a second.
const slowestReaderBytesASecond = syncFrameTargetBytes * 4

// peerWriteTimeout is the deadline on one write to a browser's socket (Server.PeerWriteTimeout):
// each frame ygo's writer takes off the socket's queue (writeToConn, peer.go) and the close frame
// a disconnect sends (sendCloseFrame). If a queued-frame write times out while ygo still accepts
// input, ygo stops writing to the socket and drops its queued frames. It keeps reading what the
// browser sent until the browser's close frame, the end of the stream or at most 5 s after the
// failure (failedWriteReadWait, server.go). It then closes the connection, which a browser still
// connected reads as 1006, with no close frame to say why. A failed close-frame write closes the
// connection immediately. If writeToConn gets ErrCloseSent, it preserves that close's handshake.
// Other write failures after ygo stops accepting input close the connection immediately.
//
// It is the time the slowest reader the budget admits needs to drain the whole budget:
//
//	73,400,320 / 262,144 = 280 s
//
// and the frame count says the same at 250 ms a frame. The deadline is armed on each write, and no
// frame of one browser's own structs is larger than the budget: the largest, a relayed message at
// the floor, takes 256 s at that rate, inside the deadline with 24 s over. A relayed drain or a
// guarded landing's commit can be larger and take longer (peerWriteQueueBytes). ygo's own 10 s
// (defaultPeerWriteTimeout, server.go) is 2,621,440 bytes at that rate, a twenty-eighth of the
// budget, and drops a reader the budget admits while the room keeps it fed: in Dispatch's drive, a
// reader taking one frame every 250 ms and holding 1.5 MB of its 70 MiB budget was dropped as 1006
// (Server.PeerWriteTimeout's doc, server.go).
//
// It buys a silent socket no memory: what one socket can make the server hold is
// peerWriteQueueBytes' bound whatever the deadline, and the deadline is only how long a socket
// that has stopped taking bytes is held before ygo stops writing to it and drops its queue, where
// its room has not first offered it the budget's worth of frames, which closes it. ygo's
// lingerClose (peer.go) reads and drops for up to this long what a browser that left the closing
// handshake unanswered still sends, but only on a connection that has CloseWrite, and closes any
// other at once. The connection Dispatch hands ygo is an awarenessLimitConn (awareness_limit.go),
// which embeds net.Conn and has no CloseWrite, so such a socket is closed at once.
const peerWriteTimeout = peerWriteQueueBytes / slowestReaderBytesASecond * time.Second
