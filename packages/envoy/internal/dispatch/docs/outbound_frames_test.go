package docs

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"slices"
	"strings"
	"testing"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/encoding"
	ygsync "github.com/reearth/ygo/sync"
)

// writtenFrame is one websocket frame as ygo's server writes it: unmasked, of opcode, final or
// not, carrying payload.
func writtenFrame(opcode byte, final bool, payload []byte) []byte {
	return append(frameHeader(opcode, final, int64(len(payload)), nil), payload...)
}

// syncMessageOf is a sync message of ygo's sync type subtype carrying content, as ygsync encodes a
// SyncStep1, a SyncStep2 and an Update alike.
func syncMessageOf(subtype uint64, content []byte) []byte {
	return encoding.EncodeBytes(func(encoder *encoding.Encoder) {
		encoder.WriteVarUint(subtype)
		encoder.WriteVarBytes(content)
	})
}

// expectedFrame is one frame of a stream the parser reads, and the class it is to answer it in.
type expectedFrame struct {
	name  string
	bytes []byte
	class outboundClass
}

// readOutboundWrites feeds frames, as one stream, to a new parser in writes cut at cuts - offsets
// into the stream, ascending - and fails unless each write answers exactly the frames whose last
// byte it carries, in order, each with the bytes it was fed and its class. Each write comes from a
// buffer whose bytes are inverted once take returns, so a frame answered over the caller's bytes
// rather than a copy of them reads differently from the frame fed.
func readOutboundWrites(t *testing.T, frames []expectedFrame, cuts []int) {
	t.Helper()
	var stream []byte
	ends := make([]int, len(frames))
	for i, frame := range frames {
		stream = append(stream, frame.bytes...)
		ends[i] = len(stream)
	}
	var parser outboundFrames
	var write []byte
	next, start := 0, 0
	for _, cut := range append(slices.Clone(cuts), len(stream)) {
		write = append(write[:0], stream[start:cut]...)
		answered := parser.take(write)
		for i := range write {
			write[i] = ^write[i]
		}
		completed := next
		for completed < len(frames) && ends[completed] <= cut {
			completed++
		}
		if len(answered) != completed-next || (completed == next && answered != nil) {
			t.Fatalf("the write of stream bytes [%d, %d) answered %s; want %s", start, cut, describeAnswered(answered), describeExpected(frames[next:completed]))
		}
		for i, got := range answered {
			want := frames[next+i]
			if !bytes.Equal(got.bytes, want.bytes) {
				t.Fatalf("the write of stream bytes [%d, %d) answered %s as %d bytes that differ from the %d fed from byte %d on", start, cut, want.name, len(got.bytes), len(want.bytes), firstDifference(got.bytes, want.bytes))
			}
			if got.class != want.class {
				t.Fatalf("%s was answered %s; want %s", want.name, outboundClassName(got.class), outboundClassName(want.class))
			}
		}
		next, start = completed, cut
	}
}

// everyByteOf is the cuts that feed a stream of frames to the parser one byte at a time.
func everyByteOf(frames []expectedFrame) []int {
	length := 0
	for _, frame := range frames {
		length += len(frame.bytes)
	}
	cuts := make([]int, max(length-1, 0))
	for i := range cuts {
		cuts[i] = i + 1
	}
	return cuts
}

// describeAnswered is what one take answered: each frame's length and class.
func describeAnswered(frames []outboundFrame) string {
	if frames == nil {
		return "nil"
	}
	parts := make([]string, len(frames))
	for i, frame := range frames {
		parts[i] = fmt.Sprintf("%d bytes %s", len(frame.bytes), outboundClassName(frame.class))
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

// describeExpected is what one take is to answer: each frame's name, length and class.
func describeExpected(frames []expectedFrame) string {
	if len(frames) == 0 {
		return "nil"
	}
	parts := make([]string, len(frames))
	for i, frame := range frames {
		parts[i] = fmt.Sprintf("%s (%d bytes %s)", frame.name, len(frame.bytes), outboundClassName(frame.class))
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

// firstDifference is the offset of the first byte at which got and want differ, or the length of
// the shorter when one is the start of the other.
func firstDifference(got, want []byte) int {
	shorter := min(len(got), len(want))
	for i := range shorter {
		if got[i] != want[i] {
			return i
		}
	}
	return shorter
}

func outboundClassName(class outboundClass) string {
	switch class {
	case outboundOrdered:
		return "ordered"
	case outboundHeld:
		return "held"
	case outboundOvertaking:
		return "overtaking"
	case outboundClose:
		return "close"
	}
	return fmt.Sprintf("class %d", class)
}

// ygo writes each message whole, but the socket's connection gets it in the writes gorilla makes,
// cut wherever they cut it, and the socket's one writer decides each frame by its class. So the
// parser answers every frame once, whole, as it was written and in the class its opcode and its
// Hocuspocus header give it, however the writes cut the stream: inside a header's length, inside
// the document's name, between the message type and the sync sub-type, one byte at a time.
func TestOutboundFramesReadsSplitFrames(t *testing.T) {
	t.Parallel()
	// longName is a document name past 127 bytes, so its length takes two varint bytes and a write
	// can end between them.
	longName := strings.Repeat("n", 200)
	// prefixLength is how many bytes the Hocuspocus header of a message of the document name takes:
	// the name's length, the name, and a one-byte message type.
	prefixLength := func(name string) int { return len(hocuspocusSyncMessage(name, nil)) }
	nameVarint := prefixLength(longName) - len(longName) - 1
	if nameVarint != 2 {
		t.Fatalf("the long name's length takes %d varint bytes; want 2, so a cut can fall between them", nameVarint)
	}

	step2 := writtenFrame(gws.BinaryMessage, true, hocuspocusSyncMessage(limitRoom, syncMessageOf(ygsync.MsgSyncStep2, bytes.Repeat([]byte("s"), 70<<10))))
	update := writtenFrame(gws.BinaryMessage, true, hocuspocusSyncMessage(longName, syncMessageOf(ygsync.MsgUpdate, bytes.Repeat([]byte("u"), 300))))
	step1 := writtenFrame(gws.BinaryMessage, true, hocuspocusSyncMessage(limitRoom, syncMessageOf(ygsync.MsgSyncStep1, []byte{1, 7, 3})))
	awareness := writtenFrame(gws.BinaryMessage, true, awarenessMessageOf(limitRoom, noAwarenessChange))
	for _, form := range []struct {
		name   string
		frame  []byte
		length byte
	}{
		{name: "SyncStep2", frame: step2, length: 127},
		{name: "Update", frame: update, length: 126},
	} {
		if form.frame[1] != form.length {
			t.Fatalf("the %s frame's length byte is %d; want %d, the length form this row cuts inside", form.name, form.frame[1], form.length)
		}
	}

	// Messages ygo writes whole, here in several frames each, as gorilla may send any message.
	held := hocuspocusSyncMessage(limitRoom, syncMessageOf(ygsync.MsgUpdate, bytes.Repeat([]byte("h"), 200)))
	heldCut := prefixLength(limitRoom) + 3
	ordered := hocuspocusSyncMessage(limitRoom, syncMessageOf(ygsync.MsgSyncStep1, bytes.Repeat([]byte{1}, 50)))
	orderedCut, orderedSecondCut := prefixLength(limitRoom)+2, prefixLength(limitRoom)+20
	overtaking := awarenessMessageOf(limitRoom, noAwarenessChange)
	overtakingCut := prefixLength(limitRoom)

	frames := []expectedFrame{
		{name: "a SyncStep2 past 65,535 bytes", bytes: step2, class: outboundHeld},
		{name: "an Update past 125 bytes, of a document whose name is past 127 bytes", bytes: update, class: outboundHeld},
		{name: "a SyncStep1", bytes: step1, class: outboundOrdered},
		{name: "an awareness message", bytes: awareness, class: outboundOvertaking},
		{name: "the first frame of an Update", bytes: writtenFrame(gws.BinaryMessage, false, held[:heldCut]), class: outboundHeld},
		{name: "a ping among the Update's frames", bytes: writtenFrame(gws.PingMessage, true, []byte("keepalive")), class: outboundOvertaking},
		{name: "the continuation frame ending the Update", bytes: writtenFrame(continuationFrame, true, held[heldCut:]), class: outboundHeld},
		{name: "the first frame of a SyncStep1", bytes: writtenFrame(gws.BinaryMessage, false, ordered[:orderedCut]), class: outboundOrdered},
		{name: "a continuation frame inside the SyncStep1", bytes: writtenFrame(continuationFrame, false, ordered[orderedCut:orderedSecondCut]), class: outboundOrdered},
		{name: "a pong among the SyncStep1's frames", bytes: writtenFrame(gws.PongMessage, true, nil), class: outboundOvertaking},
		{name: "the continuation frame ending the SyncStep1", bytes: writtenFrame(continuationFrame, true, ordered[orderedSecondCut:]), class: outboundOrdered},
		{name: "a continuation frame of no open message", bytes: writtenFrame(continuationFrame, true, []byte("no message is open")), class: outboundHeld},
		{name: "the first frame of an awareness message", bytes: writtenFrame(gws.BinaryMessage, false, overtaking[:overtakingCut]), class: outboundOvertaking},
		{name: "the continuation frame ending the awareness message", bytes: writtenFrame(continuationFrame, true, overtaking[overtakingCut:]), class: outboundOvertaking},
		{name: "a close frame", bytes: writtenFrame(gws.CloseMessage, true, binary.BigEndian.AppendUint16(nil, 1000)), class: outboundClose},
	}
	starts := make([]int, len(frames))
	for i := 1; i < len(frames); i++ {
		starts[i] = starts[i-1] + len(frames[i-1].bytes)
	}
	// The stream begins with the SyncStep2, the Update and the SyncStep1, in that order.
	step2At, updateAt, step1At := starts[0], starts[1], starts[2]
	everyHeader := make([]int, len(starts))
	for i, start := range starts {
		everyHeader[i] = start + 1
	}
	for _, row := range []struct {
		name string
		cuts []int
	}{
		{name: "in one write"},
		{name: "after byte 1 of a header", cuts: []int{step2At + 1}},
		{name: "after byte 1 of every header", cuts: everyHeader},
		{name: "inside a 16-bit length", cuts: []int{updateAt + 3}},
		{name: "inside a 64-bit length", cuts: []int{step2At + 6}},
		{name: "inside the varint of the document name's length", cuts: []int{updateAt + frameHeaderLength(update) + 1}},
		{name: "inside the document name", cuts: []int{updateAt + frameHeaderLength(update) + nameVarint + len(longName)/2}},
		{name: "between a SyncStep2's message type and its sync sub-type", cuts: []int{step2At + frameHeaderLength(step2) + prefixLength(limitRoom)}},
		{name: "between an Update's message type and its sync sub-type", cuts: []int{updateAt + frameHeaderLength(update) + prefixLength(longName)}},
		{name: "between a SyncStep1's message type and its sync sub-type", cuts: []int{step1At + frameHeaderLength(step1) + prefixLength(limitRoom)}},
		{name: "after a header and the payload's first bytes, as gorilla writes a frame past its buffer", cuts: []int{step2At + 4096}},
		{name: "at the end of every frame", cuts: starts[1:]},
		{name: "one byte at a time", cuts: everyByteOf(frames)},
	} {
		t.Run("cut "+row.name, func(t *testing.T) {
			readOutboundWrites(t, frames, row.cuts)
		})
	}

	// beyondInt64 is a frame whose 64-bit length has its top bit set, which RFC 6455 forbids and no
	// server writes; frameHeader cannot build it, so it is written out here.
	beyondInt64 := append([]byte{finalFrame | gws.BinaryMessage, 127}, bytes.Repeat([]byte{0xff}, 8)...)
	for _, row := range []struct {
		name   string
		frames []expectedFrame
	}{
		{name: "a binary frame with no payload is held", frames: []expectedFrame{
			{name: "the empty frame", bytes: writtenFrame(gws.BinaryMessage, true, nil), class: outboundHeld},
		}},
		{name: "a text frame that is no Hocuspocus message is held", frames: []expectedFrame{
			{name: "the text frame", bytes: writtenFrame(gws.TextMessage, true, []byte("hello")), class: outboundHeld},
		}},
		{name: "a document name that is not UTF-8 is held", frames: []expectedFrame{
			{name: "the frame", bytes: writtenFrame(gws.BinaryMessage, true, []byte{2, 0xff, 0xfe, hocuspocusSync, ygsync.MsgSyncStep1, 0}), class: outboundHeld},
		}},
		{name: "a message type whose varint runs past the payload is held", frames: []expectedFrame{
			{name: "the frame", bytes: writtenFrame(gws.BinaryMessage, true, append(hocuspocusSyncMessage(limitRoom, nil)[:prefixLength(limitRoom)-1], 0x80)), class: outboundHeld},
		}},
		{name: "a sync message with no sub-type is held", frames: []expectedFrame{
			{name: "the frame", bytes: writtenFrame(gws.BinaryMessage, true, hocuspocusSyncMessage(limitRoom, nil)), class: outboundHeld},
		}},
		{name: "a sync sub-type whose varint runs past the payload is held", frames: []expectedFrame{
			{name: "the frame", bytes: writtenFrame(gws.BinaryMessage, true, hocuspocusSyncMessage(limitRoom, []byte{0x80})), class: outboundHeld},
		}},
		{name: "an Update in a text frame is held", frames: []expectedFrame{
			{name: "the frame", bytes: writtenFrame(gws.TextMessage, true, hocuspocusSyncMessage(limitRoom, syncMessageOf(ygsync.MsgUpdate, []byte("u")))), class: outboundHeld},
		}},
		{name: "a sync sub-type ygo does not send is ordered", frames: []expectedFrame{
			{name: "the frame", bytes: writtenFrame(gws.BinaryMessage, true, hocuspocusSyncMessage(limitRoom, syncMessageOf(3, nil))), class: outboundOrdered},
		}},
		{name: "a SyncStatus is ordered", frames: []expectedFrame{
			{name: "the frame", bytes: writtenFrame(gws.BinaryMessage, true, documentMessage(limitRoom, hocuspocusSyncStatus, []byte{1})), class: outboundOrdered},
		}},
		{name: "a ping with no payload overtakes", frames: []expectedFrame{
			{name: "the ping", bytes: writtenFrame(gws.PingMessage, true, nil), class: outboundOvertaking},
		}},
		{name: "a close frame with no payload is a close", frames: []expectedFrame{
			{name: "the close", bytes: writtenFrame(gws.CloseMessage, true, nil), class: outboundClose},
		}},
		{name: "an opcode RFC 6455 reserves is held", frames: []expectedFrame{
			{name: "the frame", bytes: writtenFrame(0x3, true, []byte("reserved")), class: outboundHeld},
		}},
		{name: "a 64-bit length past an int64 reads as no payload", frames: []expectedFrame{
			{name: "the frame naming that length", bytes: beyondInt64, class: outboundHeld},
			{name: "the SyncStep1 after it", bytes: step1, class: outboundOrdered},
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			readOutboundWrites(t, row.frames, nil)
			readOutboundWrites(t, row.frames, everyByteOf(row.frames))
		})
	}

	for _, row := range []struct {
		name    string
		partial []byte
	}{
		{name: "a frame cut inside its 64-bit length", partial: step2[:6]},
		{name: "a frame cut inside its payload", partial: step1[:len(step1)-5]},
		{name: "nothing when no frame is partial"},
	} {
		t.Run("reset drops "+row.name, func(t *testing.T) {
			var parser outboundFrames
			if got := parser.take(row.partial); got != nil {
				t.Fatalf("take of %d bytes of a frame answered %s; want nil", len(row.partial), describeAnswered(got))
			}
			parser.reset()
			got := parser.take(awareness)
			if len(got) != 1 || !bytes.Equal(got[0].bytes, awareness) || got[0].class != outboundOvertaking {
				t.Fatalf("after reset, take of an awareness frame of %d bytes answered %s; want that frame, overtaking", len(awareness), describeAnswered(got))
			}
		})
	}
}
