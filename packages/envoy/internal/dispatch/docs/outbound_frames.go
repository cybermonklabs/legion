package docs

import (
	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/encoding"
	ygsync "github.com/reearth/ygo/sync"
)

// ygo writes each message to a document socket whole (WriteMessage), but the socket's connection
// receives bytes, not frames: gorilla puts a frame longer than its write buffer on the connection
// in two writes, the header with the payload's first bytes and then the rest (gorilla's conn.go,
// Conn.WriteMessage and Conn.write), because net.Buffers writes each buffer on its own to a
// connection that cannot write a vector, as the socket's wrapped connection cannot. The socket's
// one writer (holdWriter, store_hold.go) decides for each frame whether it waits for the store,
// so it needs every frame whole and with its class: outboundFrames reads them out of the writes.

// hocuspocusSync is the Hocuspocus message type of a sync message, as hocuspocusAwareness
// (awareness_limit.go) is of an awareness update.
const hocuspocusSync = 0

// outboundClass is what the socket's writer does with one frame.
type outboundClass int

const (
	outboundOrdered outboundClass = iota
	outboundHeld
	outboundOvertaking
	outboundClose
)

type outboundFrame struct {
	bytes []byte
	class outboundClass
}

// outboundFrames reads the frames of one socket's writes, which reach it one write at a time.
type outboundFrames struct {
	// frame is the frame being read, as far as the writes have carried it; nil between frames.
	frame []byte
	// open is set while a data message's final frame is still to come, and message is that
	// message's class, which each of its continuation frames takes.
	open    bool
	message outboundClass
}

// take parses p, the next bytes ygo wrote, and answers every whole frame p completed, in order,
// nil for none. Bytes of a frame p does not complete stay in the parser until its last byte
// arrives. Each answered frame's bytes hold the frame whole, header and payload, copied: the
// caller keeps them past this call and p's bytes are the caller's.
func (f *outboundFrames) take(p []byte) []outboundFrame {
	var frames []outboundFrame
	for len(p) > 0 {
		if f.frame == nil {
			f.frame = make([]byte, 0, frameBytesIn(p))
		}
		n := min(f.missing(), int64(len(p)))
		f.frame = append(f.frame, p[:n]...)
		p = p[n:]
		if f.missing() == 0 {
			frames = append(frames, outboundFrame{bytes: f.frame, class: f.classify(f.frame)})
			f.frame = nil
		}
	}
	return frames
}

// reset drops the partial frame the parser holds.
func (f *outboundFrames) reset() {
	f.frame = nil
}

// missing is how many more bytes the frame in hand takes: the rest of its header until the header
// is whole, then the rest of its payload.
func (f *outboundFrames) missing() int64 {
	header := frameHeaderLength(f.frame)
	if len(f.frame) < header {
		return int64(header - len(f.frame))
	}
	return max(framePayloadLength(f.frame), 0) - int64(len(f.frame)-header)
}

// frameBytesIn is how many of p's bytes the frame p begins takes, so the frame's buffer is
// allocated once when p holds the whole frame, and never past the bytes p holds whatever length
// a header names.
func frameBytesIn(p []byte) int {
	header := frameHeaderLength(p)
	if len(p) <= header {
		return len(p)
	}
	return header + int(min(max(framePayloadLength(p), 0), int64(len(p)-header)))
}

// classify is the class of frame, a whole frame, and keeps the class of the data message it
// begins for that message's continuation frames. A control frame may come between the frames of a
// message and leaves it open.
func (f *outboundFrames) classify(frame []byte) outboundClass {
	opcode := frame[0] & 0x0f
	switch {
	case opcode == gws.CloseMessage:
		return outboundClose
	case opcode == gws.PingMessage || opcode == gws.PongMessage:
		return outboundOvertaking
	case !isDataFrame(opcode):
		// An opcode RFC 6455 reserves, which gorilla never writes: nothing says what it carries.
		return outboundHeld
	}
	// A continuation frame of no open message is held for the same reason.
	class := outboundHeld
	switch {
	case beginsMessage(opcode):
		class = messageClass(frame[frameHeaderLength(frame):])
	case f.open:
		class = f.message
	}
	f.open, f.message = frame[0]&finalFrame == 0, class
	return class
}

// messageClass is the class of the message whose first frame carries payload, read from its
// Hocuspocus header and, for a sync message, its sync sub-type. A SyncStep2 and an Update carry
// the room's document, and a message whose header does not read may, so each is held. An
// awareness message carries a reader's presence and no document, and overtakes. Any other message,
// a SyncStep1 among them, carries no document but keeps its order.
func messageClass(payload []byte) outboundClass {
	_, kind, read, named := documentMessageKind(payload)
	switch {
	case !named:
		return outboundHeld
	case kind == hocuspocusAwareness:
		return outboundOvertaking
	case kind != hocuspocusSync:
		return outboundOrdered
	}
	subtype, err := encoding.NewDecoder(payload[read:]).ReadVarUint()
	if err != nil || subtype == ygsync.MsgSyncStep2 || subtype == ygsync.MsgUpdate {
		return outboundHeld
	}
	return outboundOrdered
}
