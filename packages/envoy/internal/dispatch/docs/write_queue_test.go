package docs

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The socket bounds of write_queue.go hold to their reasons, and New hands each to ygo: the byte
// budget clears the largest frame a room can send one socket, the frame count lets that budget
// close a socket sent sync answers before the count does, and the write deadline lets the slowest
// reader the budget admits drain the whole budget. ygo's own frame count, 512, fails the second,
// and its own deadline, 10 s, the third.
func TestWriteQueueBounds(t *testing.T) {
	t.Parallel()
	// hocuspocusFramingBytes covers what Hocuspocus's framing adds to a relayed message: the
	// room's name, a document's UUID, and the two message tags.
	const hocuspocusFramingBytes = 64
	// ygoPeerWriteTimeout is the deadline ygo arms on a write when Server.PeerWriteTimeout is
	// unset (defaultPeerWriteTimeout, provider/websocket/server.go).
	const ygoPeerWriteTimeout = 10 * time.Second

	if largest := maxMessageBytes + hocuspocusFramingBytes; peerWriteQueueBytes <= largest {
		t.Errorf("the write queue's budget is %d bytes, want more than the largest frame a room can send one socket, a relayed message at the floor and its framing, %d: a budget at or under it closes an honest reader holding one such frame at the next",
			peerWriteQueueBytes, largest)
	}
	if queued := peerWriteQueueFrames * syncFrameTargetBytes; queued <= peerWriteQueueBytes {
		t.Errorf("the write queue holds %d frames, %d bytes at the sync frame target of %d, want more than the byte budget's %d: at or under it the count, not the budget, closes a socket sent sync answers",
			peerWriteQueueFrames, queued, syncFrameTargetBytes, peerWriteQueueBytes)
	}
	if drain := time.Duration(peerWriteQueueBytes) * time.Second / slowestReaderBytesASecond; peerWriteTimeout < drain {
		t.Errorf("the write deadline is %v, want at least the %v a reader at %d bytes a second takes to drain the %d-byte budget: a shorter one drops a reader the budget admits",
			peerWriteTimeout, drain, slowestReaderBytesASecond, peerWriteQueueBytes)
	}
	if peerWriteTimeout <= ygoPeerWriteTimeout {
		t.Errorf("the write deadline is %v, want more than ygo's own %v, which drops a reader the budget admits while the room keeps it fed",
			peerWriteTimeout, ygoPeerWriteTimeout)
	}

	service := newSeamService(t, testServiceDeps(storetest.Open(t)))
	if service.srv.MaxMessageBytes != maxMessageBytes || service.srv.PeerWriteQueueSize != peerWriteQueueFrames ||
		service.srv.PeerWriteQueueBytes != peerWriteQueueBytes || service.srv.PeerWriteTimeout != peerWriteTimeout {
		t.Errorf("a service given no deadline hands ygo a message floor of %d bytes, a queue of %d frames and %d bytes and a write deadline of %v, want write_queue.go's %d, %d, %d and %v: the bounds hold only where ygo is given them",
			service.srv.MaxMessageBytes, service.srv.PeerWriteQueueSize, service.srv.PeerWriteQueueBytes, service.srv.PeerWriteTimeout,
			maxMessageBytes, peerWriteQueueFrames, peerWriteQueueBytes, peerWriteTimeout)
	}
}
