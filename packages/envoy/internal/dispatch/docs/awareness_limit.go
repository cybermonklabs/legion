package docs

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"sync/atomic"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/awareness"
	"github.com/reearth/ygo/encoding"
	"github.com/reearth/ygo/provider/websocket"
)

const (
	maxAwarenessClientsPerSocket = 4
	maxAwarenessMessageBytes     = 256 << 10
	maxMoveRecordBytes           = 1 << 20
	maxDocumentMessageHeader     = 512
	continuationFrame            = 0x0
	finalFrame                   = 0x80
	maskedFrame                  = 0x80
	maxFrameHeader               = 14
	hocuspocusSync               = 0
	hocuspocusAwareness          = 1
	hocuspocusSyncReply          = 4
	hocuspocusStateless          = 5
	syncStep1                    = 0
	syncStep2                    = 1
)

type pageAwareness struct {
	relay  *awarenessRelay
	room   string
	shares bool
	client uint64
	known  bool
	came   bool
	left   bool
	aw     *awareness.Awareness
}

func (p *pageAwareness) admits(config websocket.ConnectionConfig) {
	if p != nil {
		p.shares = !config.ReadOnly || config.AwarenessWhileReadOnly
	}
}

func (p *pageAwareness) ownOf(entries []awarenessEntry, greeted bool) []awarenessEntry {
	if p == nil {
		return entries
	}
	if greeted && !p.known && len(entries) == 1 && !entries[0].removed {
		p.client, p.known = entries[0].client, true
	}
	if !p.known {
		return entries
	}
	return slices.DeleteFunc(entries, func(entry awarenessEntry) bool { return entry.client != p.client })
}

func (p *pageAwareness) announce(entry awarenessEntry) {
	if p.shares {
		p.relay.announce(p, entry)
	}
}

func (p *pageAwareness) leave() {
	p.relay.leave(p)
}

func beginsMessage(opcode byte) bool {
	return opcode == gws.TextMessage || opcode == gws.BinaryMessage
}

func isDataFrame(opcode byte) bool {
	return beginsMessage(opcode) || opcode == continuationFrame
}

var noAwarenessChange = []byte{0}

type awarenessLimitMode int

const (
	limitIdle awarenessLimitMode = iota
	limitDeciding
	limitAwareness
	limitMoveRecord
	limitPassing
	limitSkipping
	limitRefusing
)

type awarenessLimitWriter struct {
	http.ResponseWriter
	room     string
	logger   *slog.Logger
	end      *socketEnd
	sockets  *atomic.Int64
	received *time.Time
	page     *pageAwareness
	moves    *moveRecordQueue
	hijacked bool
}

func (w *awarenessLimitWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, buffers, err := http.NewResponseController(w.ResponseWriter).Hijack()
	if err != nil {
		return nil, nil, err
	}
	w.hijacked = true
	if w.sockets != nil {
		w.sockets.Add(1)
	}
	conn = &socketEndConn{Conn: conn, end: w.end}
	var pending []byte
	if held := buffers.Reader.Buffered(); held > 0 {
		head, _ := buffers.Reader.Peek(held)
		pending = bytes.Clone(head)
	}
	filtered := newAwarenessLimitConn(conn, w.room, pending, w.logger, w.end)
	filtered.received, filtered.page = w.received, w.page
	filtered.moves = w.moves
	buffers.Reader.Reset(filtered)
	return filtered, buffers, nil
}

func (w *awarenessLimitWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

type awarenessLimitConn struct {
	net.Conn
	room          string
	end           *socketEnd
	logger        *slog.Logger
	live          map[uint64]struct{}
	src           *bufio.Reader
	out           bytes.Buffer
	through       int64
	message       []byte
	mode          awarenessLimitMode
	name          string
	key           [4]byte
	completing    bool
	abandoned     bool
	received      *time.Time
	page          *pageAwareness
	greeted       bool
	own           *awarenessEntry
	moves         *moveRecordQueue
	stateTransfer bool
}

func newAwarenessLimitConn(conn net.Conn, room string, pending []byte, logger *slog.Logger, end *socketEnd) *awarenessLimitConn {
	var source io.Reader = conn
	if len(pending) > 0 {
		source = io.MultiReader(bytes.NewReader(pending), conn)
	}
	return &awarenessLimitConn{Conn: conn, room: room, end: end, logger: logger, live: make(map[uint64]struct{}), src: bufio.NewReader(source)}
}

// CloseWrite shuts the connection's write side alone (closeWrite).
func (c *awarenessLimitConn) CloseWrite() error { return closeWrite(c.Conn) }

func (c *awarenessLimitConn) Read(p []byte) (int, error) {
	if c.abandoned {
		return 0, c.discard()
	}
	for c.out.Len() == 0 && c.through == 0 {
		if err := c.readFrame(); err != nil {
			return 0, err
		}
	}
	if c.completing {
		if left := int64(c.out.Len()) + c.through; left > 1 {
			p = p[:min(int64(len(p)), left-1)]
		} else {
			if err := c.completeMessage(); err != nil {
				return 0, err
			}
			read, err := c.out.Read(p)
			c.receive()
			return read, err
		}
	}
	if c.out.Len() > 0 {
		return c.out.Read(p)
	}
	if int64(len(p)) > c.through {
		p = p[:c.through]
	}
	read, err := c.src.Read(p)
	c.through -= int64(read)
	return read, err
}

func (c *awarenessLimitConn) receive() {
	if c.received != nil {
		*c.received = time.Now()
	}
}

func (c *awarenessLimitConn) completeMessage() error {
	if c.through == 1 {
		last, err := c.src.ReadByte()
		if err != nil {
			return err
		}
		c.through = 0
		c.out.WriteByte(last)
	}
	if c.end.refusesMessage() {
		logTo(c.logger).Debug("dispatch: drop a message a document socket's page completed after the socket ended", "room", c.room)
		c.out.Reset()
		c.abandoned = true
		return c.discard()
	}
	if own := c.own; own != nil {
		c.own = nil
		c.page.announce(*own)
	}
	if c.moves != nil {
		c.moves.lastStateTransfer.Store(c.stateTransfer)
	}
	c.stateTransfer = false
	c.completing = false
	return nil
}

func (c *awarenessLimitConn) discard() error {
	if _, err := io.Copy(io.Discard, c.src); err != nil {
		return err
	}
	return io.EOF
}

func (c *awarenessLimitConn) readFrame() error {
	var header [maxFrameHeader]byte
	if _, err := io.ReadFull(c.src, header[:2]); err != nil {
		return err
	}
	length := frameHeaderLength(header[:2])
	if _, err := io.ReadFull(c.src, header[2:length]); err != nil {
		return err
	}
	payload := framePayloadLength(header[:length])
	opcode := header[0] & 0x0f
	final := header[0]&finalFrame != 0
	starts := opcode == gws.BinaryMessage
	c.completing = final && isDataFrame(opcode)
	if beginsMessage(opcode) && c.mode != limitPassing && payload >= 0 && c.end.refusesMessage() {
		logTo(c.logger).Debug("dispatch: drop a message a document socket's page began after the socket ended", "room", c.room)
		c.message = c.message[:0]
		return c.refuse(payload, final)
	}
	if payload < 0 || header[1]&maskedFrame == 0 || (!starts && opcode != continuationFrame) || starts == (c.mode != limitIdle) {
		c.out.Write(header[:length])
		c.through = max(payload, 0)
		return nil
	}
	copy(c.key[:], header[length-4:length])
	switch c.mode {
	case limitPassing:
		c.out.Write(header[:length])
		c.through = payload
		if final {
			c.mode = limitIdle
		}
		return nil
	case limitSkipping:
		return c.skip(payload, final)
	case limitRefusing:
		return c.refuse(payload, final)
	case limitAwareness:
		return c.collect(payload, final)
	case limitMoveRecord:
		return c.collectMoveRecord(payload, final)
	default:
		return c.decide(payload, final)
	}
}

func (c *awarenessLimitConn) decide(payload int64, final bool) error {
	want := payload
	if room := int64(maxDocumentMessageHeader - len(c.message)); want > room {
		want = room &^ 3
	}
	if want == 0 && payload != 0 {
		return fmt.Errorf("dispatch: a document socket's message does not name its document and type within %d bytes", maxDocumentMessageHeader)
	}
	start := len(c.message)
	c.message = append(c.message, make([]byte, want)...)
	if _, err := io.ReadFull(c.src, c.message[start:]); err != nil {
		return err
	}
	c.unmask(start)
	rest := payload - want
	name, kind, read, named := documentMessageKind(c.message)
	switch {
	case !named && rest > 0:
		return fmt.Errorf("dispatch: a document socket's message does not name its document and type within %d bytes", maxDocumentMessageHeader)
	case !named && final:
		return fmt.Errorf("dispatch: a document socket's %d-byte message names neither a document nor a type", len(c.message))
	case !named:
		c.mode = limitDeciding
		return nil
	case kind == hocuspocusAwareness:
		c.name = name
		c.message = append(c.message[:0], c.message[read:]...)
		c.mode = limitAwareness
		return c.collect(rest, final)
	case kind == hocuspocusSync || kind == hocuspocusSyncReply:
		subtype, err := encoding.NewDecoder(c.message[read:]).ReadVarUint()
		if err != nil && !final && rest == 0 && len(c.message) < maxDocumentMessageHeader {
			c.mode = limitDeciding
			return nil
		}
		c.greeted = err == nil && kind == hocuspocusSync && subtype == syncStep1
		c.stateTransfer = err == nil && name == c.room && subtype == syncStep2
		c.pass(rest, final)
		return nil
	case kind == hocuspocusStateless && name == c.room && c.moves != nil && c.moves.enabled.Load():
		c.mode = limitMoveRecord
		return c.collectMoveRecord(rest, final)
	default:
		c.greeted = false
		c.pass(rest, final)
		return nil
	}
}

func (c *awarenessLimitConn) collectMoveRecord(n int64, final bool) error {
	if n > int64(maxMoveRecordBytes-len(c.message)) {
		return fmt.Errorf("%w: more than %d bytes", errMoveRecord, maxMoveRecordBytes)
	}
	start := len(c.message)
	c.message = append(c.message, make([]byte, n)...)
	if _, err := io.ReadFull(c.src, c.message[start:]); err != nil {
		return err
	}
	c.unmask(start)
	if !final {
		return nil
	}
	if c.end.refusesMessage() {
		c.message = nil
		c.abandoned = true
		return c.discard()
	}
	_, _, read, _ := documentMessageKind(c.message)
	handled, err := c.moves.collect(c.message[read:])
	if err != nil {
		return err
	}
	if !handled {
		c.writeFrame(gws.BinaryMessage, true, c.message)
	}
	c.mode, c.greeted = limitIdle, false
	c.completing = !handled
	c.message = nil
	return nil
}

func (c *awarenessLimitConn) collect(n int64, final bool) error {
	if int64(len(c.message))+n > maxAwarenessMessageBytes {
		logTo(c.logger).Debug("dispatch: drop a document socket's awareness message past the size one carries",
			"room", c.room, "bytes", int64(len(c.message))+n, "limit", maxAwarenessMessageBytes)
		c.message = c.message[:0]
		return c.skip(n, final)
	}
	start := len(c.message)
	c.message = append(c.message, make([]byte, n)...)
	if _, err := io.ReadFull(c.src, c.message[start:]); err != nil {
		return err
	}
	c.unmask(start)
	c.mode = limitAwareness
	if !final {
		return nil
	}
	c.mode = limitIdle
	if update, passes := c.allowed(c.message); passes {
		c.writeAwareness(update)
	}
	c.greeted = false
	c.message = c.message[:0]
	return nil
}

func (c *awarenessLimitConn) skip(n int64, final bool) error {
	if err := c.drop(limitSkipping, n, final); err != nil {
		return err
	}
	if final {
		c.greeted = false
		c.writeAwareness(nil)
	}
	return nil
}

func (c *awarenessLimitConn) refuse(n int64, final bool) error {
	return c.drop(limitRefusing, n, final)
}

func (c *awarenessLimitConn) drop(mode awarenessLimitMode, n int64, final bool) error {
	c.mode = mode
	if _, err := io.CopyN(io.Discard, c.src, n); err != nil {
		return err
	}
	if final {
		c.mode = limitIdle
	}
	return nil
}

func (c *awarenessLimitConn) pass(rest int64, final bool) {
	c.writeFrame(gws.BinaryMessage, final && rest == 0, c.message)
	c.message = c.message[:0]
	if rest > 0 {
		c.out.Write(frameHeader(continuationFrame, final, rest, c.key[:]))
		c.through = rest
	}
	c.mode = limitIdle
	if !final {
		c.mode = limitPassing
	}
}

func (c *awarenessLimitConn) unmask(start int) {
	for i := start; i < len(c.message); i++ {
		c.message[i] ^= c.key[(i-start)%4]
	}
}

func (c *awarenessLimitConn) allowed(message []byte) (update []byte, passes bool) {
	update, err := encoding.NewDecoder(message).ReadVarBytes()
	if err != nil {
		logTo(c.logger).Debug("dispatch: drop a document socket's awareness message the filter cannot read", "room", c.room, "error", err)
		return nil, true
	}
	entries, err := decodeAwarenessEntries(update)
	if err != nil {
		logTo(c.logger).Debug("dispatch: drop a document socket's awareness update the filter cannot read", "room", c.room, "error", err)
		return nil, true
	}
	if entries = browserEntries(entries); len(entries) > 0 {
		if entries = c.page.ownOf(entries, c.greeted); len(entries) == 0 {
			return nil, false
		}
	}
	kept := make([][]byte, 0, len(entries))
	for _, entry := range entries {
		_, held := c.live[entry.client]
		switch {
		case entry.removed:
			if !held {
				continue
			}
			delete(c.live, entry.client)
		case held:
		case len(c.live) < maxAwarenessClientsPerSocket:
			c.live[entry.client] = struct{}{}
		default:
			continue
		}
		kept = append(kept, entry.raw)
		if c.page != nil && c.page.known {
			c.own = &awarenessEntry{client: entry.client, clock: entry.clock, raw: bytes.Clone(entry.raw), removed: entry.removed}
		}
	}
	if dropped := len(entries) - len(kept); dropped > 0 {
		logTo(c.logger).Debug("dispatch: drop the awareness clients a document socket may not hold",
			"room", c.room, "dropped", dropped, "held", len(c.live), "limit", maxAwarenessClientsPerSocket)
	}
	return encodeAwarenessEntries(kept), true
}

func (c *awarenessLimitConn) writeAwareness(update []byte) {
	if update == nil {
		update = noAwarenessChange
	}
	c.writeFrame(gws.BinaryMessage, true, encoding.EncodeBytes(func(encoder *encoding.Encoder) {
		encoder.WriteVarString(c.name)
		encoder.WriteVarUint(hocuspocusAwareness)
		encoder.WriteVarBytes(update)
	}))
}

func (c *awarenessLimitConn) writeFrame(opcode byte, final bool, payload []byte) {
	c.out.Write(frameHeader(opcode, final, int64(len(payload)), c.key[:]))
	for i, b := range payload {
		c.out.WriteByte(b ^ c.key[i%4])
	}
}

func documentMessageKind(message []byte) (name string, kind uint64, read int, named bool) {
	decoder := encoding.NewDecoder(message)
	name, err := decoder.ReadVarString()
	if err != nil {
		return "", 0, 0, false
	}
	kind, err = decoder.ReadVarUint()
	if err != nil {
		return "", 0, 0, false
	}
	return name, kind, len(message) - decoder.Remaining(), true
}

func frameHeaderLength(header []byte) int {
	if len(header) < 2 {
		return 2
	}
	length := 2
	switch header[1] &^ maskedFrame {
	case 126:
		length += 2
	case 127:
		length += 8
	}
	if header[1]&maskedFrame != 0 {
		length += 4
	}
	return length
}

func framePayloadLength(header []byte) int64 {
	switch length := int64(header[1] &^ maskedFrame); length {
	case 126:
		return int64(binary.BigEndian.Uint16(header[2:4]))
	case 127:
		if named := binary.BigEndian.Uint64(header[2:10]); named <= uint64(1<<63-1) {
			return int64(named)
		}
		return -1
	default:
		return length
	}
}

func frameHeader(opcode byte, final bool, length int64, key []byte) []byte {
	header := append(make([]byte, 0, maxFrameHeader), opcode)
	if final {
		header[0] |= finalFrame
	}
	var mask byte
	if key != nil {
		mask = maskedFrame
	}
	switch {
	case length < 126:
		header = append(header, mask|byte(length))
	case length <= 0xffff:
		header = binary.BigEndian.AppendUint16(append(header, mask|126), uint16(length))
	default:
		header = binary.BigEndian.AppendUint64(append(header, mask|127), uint64(length))
	}
	return append(header, key...)
}
