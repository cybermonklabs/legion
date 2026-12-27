package api

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const documentPrivacyTestClose = "\x88\x17\x11\x3cDOC_ADMISSION_REVOKED"

const documentPrivacyTestUpgrade = "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n"

type documentPrivacyWire struct {
	net.Conn
	bytes.Buffer
	closed bool
	short  bool
}

func (c *documentPrivacyWire) Read(p []byte) (int, error) { return c.Buffer.Read(p) }

func (c *documentPrivacyWire) Write(p []byte) (int, error) {
	if c.short {
		return c.Buffer.Write(p[:len(p)-1])
	}
	return c.Buffer.Write(p)
}

func (c *documentPrivacyWire) Close() error {
	c.closed = true
	return nil
}

func newDocumentPrivacyConnection(conn net.Conn) (*documentPrivacyConn, *documentSocketPrivacy) {
	privacy := &documentSocketPrivacy{epoch: make(chan struct{}), allowed: true, read: true, allPublic: true}
	return &documentPrivacyConn{Conn: conn, writer: &documentPrivacyWriter{
		server: &server{deps: Deps{System: &store.Store{}}},
		reader: documentSocketReader{privacy: privacy},
		ctx:    context.Background(),
	}}, privacy
}

func TestDocumentPrivacyAllowsOnlyItsStaticCloseAtAFrameBoundary(t *testing.T) {
	t.Parallel()
	closing := []byte(documentPrivacyTestClose)
	for _, row := range []struct {
		name   string
		before [][]byte
		write  []byte
		pass   bool
	}{
		{name: "the complete static close", write: closing, pass: true},
		{name: "bytes after the close", write: append(bytes.Clone(closing), 0x82, 1, 'x')},
		{name: "another close reason", write: []byte("\x88\x08\x11\x3csecret")},
		{name: "another close code", write: []byte("\x88\x17\x11\x3dDOC_ADMISSION_REVOKED")},
		{name: "an empty write", write: nil},
		{name: "a split close header", write: closing[:1]},
		{name: "a binary document frame", write: []byte{0x82, 1, 'x'}},
		{name: "close bytes inside a short data payload", before: [][]byte{{0x82, byte(len(closing))}}, write: closing},
		{name: "close bytes inside a sixteen-bit data payload", before: [][]byte{{0x82, 126, 0, byte(len(closing))}}, write: closing},
		{name: "close bytes inside a sixty-four-bit data payload", before: [][]byte{{0x82, 127, 0, 0, 0, 0, 0, 0, 0, byte(len(closing))}}, write: closing},
		{name: "an incomplete data header", before: [][]byte{{0x82}}, write: closing},
		{name: "an incomplete extended data header", before: [][]byte{{0x82, 126, 0}}, write: closing},
		{name: "the boundary after a masked frame", before: [][]byte{{0x82, 0x81, 1, 2}, {3, 4, 'a' ^ 1}}, write: closing, pass: true},
		{name: "the boundary after split header and payload writes", before: [][]byte{{0x82}, {126}, {0}, {3, 'a'}, {'b'}, {'c'}}, write: closing, pass: true},
		{name: "the boundary after a sixty-four-bit frame", before: [][]byte{{0x82, 127}, {0, 0, 0}, {0, 0, 0, 0, 3}, {'a', 'b', 'c'}}, write: closing, pass: true},
		{name: "the boundary after two frames in one write", before: [][]byte{{0x82, 1, 'a', 0x82, 1, 'b'}}, write: closing, pass: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			wire := &documentPrivacyWire{}
			conn, privacy := newDocumentPrivacyConnection(wire)
			write := func(p []byte) {
				t.Helper()
				if n, err := conn.Write(p); n != len(p) || err != nil {
					t.Fatalf("write the authorized bytes: %d, %v; want %d, nil", n, err, len(p))
				}
			}
			write([]byte(documentPrivacyTestUpgrade))
			for _, part := range row.before {
				write(part)
			}
			wire.Reset()
			privacy.allowed = false
			n, err := conn.Write(row.write)
			if row.pass {
				if n != len(closing) || err != nil || wire.closed || !bytes.Equal(wire.Bytes(), closing) {
					t.Fatalf("write the static close: %d, %v, closed=%t, bytes=%x; want the whole close unchanged on an open connection", n, err, wire.closed, wire.Bytes())
				}
				return
			}
			if n != 0 || !errors.Is(err, net.ErrClosed) || !wire.closed || wire.Len() != 0 {
				t.Fatalf("write refused bytes: %d, %v, closed=%t, bytes=%x; want no bytes and a closed connection", n, err, wire.closed, wire.Bytes())
			}
			if n, err := conn.Write(closing); n != 0 || !errors.Is(err, net.ErrClosed) || wire.Len() != 0 {
				t.Fatalf("a close after the refused write escaped: %d, %v, bytes=%x", n, err, wire.Bytes())
			}
		})
	}
}

func TestDocumentPrivacyDoesNotTreatAShortWriteAsAFrameBoundary(t *testing.T) {
	t.Parallel()
	wire := &documentPrivacyWire{}
	conn, privacy := newDocumentPrivacyConnection(wire)
	if _, err := conn.Write([]byte(documentPrivacyTestUpgrade)); err != nil {
		t.Fatal(err)
	}
	wire.short = true
	frame := []byte{0x82, 1, 'a'}
	if n, err := conn.Write(frame); n != len(frame)-1 || err != nil {
		t.Fatalf("the short write returned %d, %v; want %d, nil", n, err, len(frame)-1)
	}
	wire.short = false
	wire.Reset()
	privacy.allowed = false
	if n, err := conn.Write([]byte(documentPrivacyTestClose)); n != 0 || !errors.Is(err, net.ErrClosed) || wire.Len() != 0 {
		t.Fatalf("a close after the partial data write escaped: %d, %v, bytes=%x", n, err, wire.Bytes())
	}
}

type documentPrivacyDiscard struct{ net.Conn }

func (documentPrivacyDiscard) Write(p []byte) (int, error) { return io.Discard.Write(p) }

//nolint:paralleltest // it counts allocations with testing.AllocsPerRun, which counts every goroutine of the process.
func TestDocumentPrivacyFrameTrackingAddsNoPublicWriteAllocations(t *testing.T) {
	conn, _ := newDocumentPrivacyConnection(documentPrivacyDiscard{})
	if _, err := conn.Write([]byte(documentPrivacyTestUpgrade)); err != nil {
		t.Fatal(err)
	}
	writer := conn.writer
	baseline := testing.AllocsPerRun(100, func() {
		if allowed, err := writer.server.documentRoomReads(writer.ctx, writer.reader, writer.room); err != nil || !allowed {
			t.Fatalf("the cached public read failed: allowed=%t, error=%v", allowed, err)
		}
	})
	frame := []byte{0x82, 1, 'a'}
	withTracking := testing.AllocsPerRun(100, func() {
		if n, err := conn.Write(frame); n != len(frame) || err != nil {
			t.Fatalf("the cached public write failed: %d, %v", n, err)
		}
	})
	if withTracking != baseline {
		t.Errorf("tracking a public write allocates %g times, its unchanged authorization allocates %g times; want no added allocation", withTracking, baseline)
	}
}
