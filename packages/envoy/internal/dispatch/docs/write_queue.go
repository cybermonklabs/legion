package docs

import "time"

// The bounds New hands ygo's server for each browser's document socket: the largest message ygo
// reads from it (maxMessageBytes), the bytes and the frames ygo queues for it before it closes it
// (peerWriteQueueBytes, peerWriteQueueFrames) and the deadline on one write to it
// (peerWriteTimeout). Every ygo name below is the pinned fork's, github.com/cybermonklabs/ygo,
// package provider/websocket.

// maxMessageBytes is the most one websocket message a browser sends may carry
// (Server.MaxMessageBytes). gorilla/websocket closes a socket whose message passes it, with 1009,
// on which the pinned @hocuspocus/provider stops reconnecting
// (packages/contracts/src/dispatch-api-limits.ts). It is ygo's own default, 64 MiB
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
// next, which it could not have avoided. That frame is a SyncStep2 or Update ygo relays from
// another browser of the room as it arrived (broadcastSync, peer.go), which the floor holds to
// maxMessageBytes, 67,108,864 bytes, with Hocuspocus's framing of the room's name, a document's
// UUID, and the two message tags under 64 bytes; an update the server sends a room itself is held
// to the same 64 MiB (Server.MaxUpdateBytes' default). The 6,291,456 bytes beyond it are what a
// reader may fall behind past one such frame before it is closed; a reader of a document whose
// frames are far smaller may fall nearly the whole budget behind.
//
// ygo logs the close at Warn, "peer queued bytes over budget; closing peer", with the room, the
// path that offered the frame, the socket's queued bytes, this budget, the refused frame and the
// frame count (closeOverBudgetLocked), through Server.Logger, which New sets to Deps.Logger.
const peerWriteQueueBytes = 70 << 20

// syncFrameTargetBytes is the size the pinned fork cuts its answer to a SyncStep1 to: Update
// frames of up to 64 KiB each, then a SyncStep2 (stateFrameBytes, peer.go;
// EncodeSyncStep2Split, sync/sync.go). A single struct longer than it goes whole, and so can the
// last frame where the room holds parked structs, so it is a target rather than a cap; it is what
// the frames of an ordinary answer come out at, and so what sets how many a queue must hold.
const syncFrameTargetBytes = 64 << 10

// peerWriteQueueFrames is the frames ygo may queue for one socket whatever their size
// (Server.PeerWriteQueueSize): what peerWriteQueueBytes allows at syncFrameTargetBytes each, and
// one more, 1,121, so a socket sent sync answers reaches the byte budget before the count. ygo's
// default, 512 (defaultPeerWriteQueueSize, server.go), tops such a queue out at about 33.5 MB,
// under the budget, so the count and never the budget would close it; and since ygo closes a
// socket whose answer does not fit the queue (Server.PeerWriteQueueSize, writeSeries), it could
// not answer a room of more than about 32 MiB of state at all. The count costs no memory the
// budget does not bound: a queue of this many frames passes the budget only where its frames are
// larger than the target, and the budget closes that socket first.
//
// No frame count bounds bytes, and no byte budget bounds a queue's length: frames far under the
// target, such as keystrokes relayed into a busy room, fill the count while the budget holds
// little, and the count closes that socket. Either close leaves the browser to reconnect and sync
// again (Server.PeerWriteQueueSize).
const peerWriteQueueFrames = peerWriteQueueBytes/syncFrameTargetBytes + 1

// slowestReaderBytesASecond is the slowest reader the write queue's bounds are written to keep, in
// bytes a second: one taking a frame of the sync target every 250 ms, 262,144 bytes a second.
const slowestReaderBytesASecond = syncFrameTargetBytes * 4

// peerWriteTimeout is the deadline on one write to a browser's socket (Server.PeerWriteTimeout):
// each frame ygo's writer takes off the socket's queue (writeToConn, peer.go) and the close frame
// a disconnect sends (sendCloseFrame). A write that passes it closes the connection, which the
// browser reads as 1006, with no close frame to say why.
//
// It is the time the slowest reader the budget admits needs to drain the whole budget:
//
//	73,400,320 / 262,144 = 280 s
//
// and the frame count says the same, 1,121 frames at 250 ms each being 280.25 s. The deadline is
// armed on each write, and no one write is larger than the budget: the largest frame a room can
// send one socket, a relayed message at the floor, takes 256 s at that rate, inside the deadline
// with 24 s over. ygo's own 10 s (defaultPeerWriteTimeout, server.go) is 2,621,440 bytes at that
// rate, a twenty-eighth of the budget, and drops a reader the budget admits while the room keeps
// it fed: in Dispatch's drive, a reader taking one frame every 250 ms and holding 1.5 MB of its
// 70 MiB budget was dropped as 1006 (Server.PeerWriteTimeout's doc, server.go).
//
// It buys a silent socket no memory: what one socket can make the server hold is
// peerWriteQueueBytes' bound whatever the deadline, and the deadline is only how long a socket
// that has stopped taking bytes is held before ygo gives up on it, where its room has not first
// offered it the budget's worth of frames, which closes it. ygo also reads and drops what a closed
// socket's browser still sends for up to this long before it closes the socket (lingerClose,
// peer.go), holding only the socket meanwhile.
const peerWriteTimeout = peerWriteQueueBytes / slowestReaderBytesASecond * time.Second
