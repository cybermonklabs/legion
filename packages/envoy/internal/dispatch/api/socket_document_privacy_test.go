package api

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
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

type documentPrivacyHijackWriter struct {
	*httptest.ResponseRecorder
	conn net.Conn
}

func (w *documentPrivacyHijackWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return w.conn, bufio.NewReadWriter(bufio.NewReader(w.conn), bufio.NewWriter(w.conn)), nil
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

func TestDocumentPrivacyPreHijackRefusalChecksAccessOnCancelledContext(t *testing.T) {
	t.Parallel()
	const process = "proc-a"
	for _, row := range []struct {
		name        string
		allowed     bool
		checkFails  bool
		answer      func(http.ResponseWriter)
		wantStatus  int
		wantBody    string
		wantType    string
		wantVersion string
		wantUpgrade string
	}{
		{
			name:    "unreadable 500 room unavailable becomes missing 404",
			allowed: false,
			answer: func(w http.ResponseWriter) {
				http.Error(w, "room unavailable", http.StatusInternalServerError)
			},
			wantStatus: http.StatusNotFound,
			wantBody:   "document not found\n",
			wantType:   "text/plain; charset=utf-8",
		},
		{
			name:    "readable 500 room unavailable stays 500",
			allowed: true,
			answer: func(w http.ResponseWriter) {
				http.Error(w, "room unavailable", http.StatusInternalServerError)
			},
			wantStatus: http.StatusInternalServerError,
			wantBody:   "room unavailable\n",
			wantType:   "text/plain; charset=utf-8",
		},
		{
			name:    "unreadable 401 becomes missing 404",
			allowed: false,
			answer: func(w http.ResponseWriter) {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
			},
			wantStatus: http.StatusNotFound,
			wantBody:   "document not found\n",
			wantType:   "text/plain; charset=utf-8",
		},
		{
			name:    "readable 401 stays 401",
			allowed: true,
			answer: func(w http.ResponseWriter) {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
			},
			wantStatus: http.StatusUnauthorized,
			wantBody:   "unauthorized\n",
			wantType:   "text/plain; charset=utf-8",
		},
		{
			name:    "unreadable 503 JSON becomes plain missing 404",
			allowed: false,
			answer: func(w http.ResponseWriter) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"code":"SIGNIN_UNAVAILABLE","error":"unavailable"}` + "\n"))
			},
			wantStatus: http.StatusNotFound,
			wantBody:   "document not found\n",
			wantType:   "text/plain; charset=utf-8",
		},
		{
			name:    "readable 503 JSON stays 503 JSON",
			allowed: true,
			answer: func(w http.ResponseWriter) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"code":"SIGNIN_UNAVAILABLE","error":"unavailable"}` + "\n"))
			},
			wantStatus: http.StatusServiceUnavailable,
			wantBody:   `{"code":"SIGNIN_UNAVAILABLE","error":"unavailable"}` + "\n",
			wantType:   "application/json",
		},
		{
			name:    "unreadable gorilla refusal clears websocket headers",
			allowed: false,
			answer: func(w http.ResponseWriter) {
				w.Header().Set("Upgrade", "websocket")
				w.Header().Set("Sec-Websocket-Version", "13")
				http.Error(w, http.StatusText(http.StatusUpgradeRequired), http.StatusUpgradeRequired)
			},
			wantStatus: http.StatusNotFound,
			wantBody:   "document not found\n",
			wantType:   "text/plain; charset=utf-8",
		},
		{
			name:    "readable gorilla refusal keeps websocket headers",
			allowed: true,
			answer: func(w http.ResponseWriter) {
				w.Header().Set("Upgrade", "websocket")
				w.Header().Set("Sec-Websocket-Version", "13")
				http.Error(w, http.StatusText(http.StatusUpgradeRequired), http.StatusUpgradeRequired)
			},
			wantStatus:  http.StatusUpgradeRequired,
			wantBody:    http.StatusText(http.StatusUpgradeRequired) + "\n",
			wantType:    "text/plain; charset=utf-8",
			wantVersion: "13",
			wantUpgrade: "websocket",
		},
		{
			name:       "failed access check fails closed to missing 404",
			checkFails: true,
			answer: func(w http.ResponseWriter) {
				http.Error(w, "room unavailable", http.StatusInternalServerError)
			},
			wantStatus: http.StatusNotFound,
			wantBody:   "document not found\n",
			wantType:   "text/plain; charset=utf-8",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			recorder := httptest.NewRecorder()
			recorder.Header().Set(docs.ProcessHeader, process)
			privacy := &documentSocketPrivacy{epoch: make(chan struct{}), allowed: row.allowed, read: true, allPublic: true}
			deps := Deps{System: &store.Store{}}
			if row.checkFails {
				deps.System = nil
			}
			writer := &documentPrivacyWriter{
				ResponseWriter: recorder,
				server:         &server{deps: deps},
				reader:         documentSocketReader{privacy: privacy},
				room:           "room-1",
				ctx:            ctx,
			}
			row.answer(writer)
			if recorder.Code != row.wantStatus {
				t.Fatalf("status = %d, want %d; body = %q", recorder.Code, row.wantStatus, recorder.Body.String())
			}
			if got := recorder.Body.String(); got != row.wantBody {
				t.Fatalf("body = %q, want %q", got, row.wantBody)
			}
			if got := recorder.Header().Get("Content-Type"); got != row.wantType {
				t.Fatalf("Content-Type = %q, want %q", got, row.wantType)
			}
			if got := recorder.Header().Get(docs.ProcessHeader); got != process {
				t.Fatalf("%s = %q, want %q", docs.ProcessHeader, got, process)
			}
			if got := recorder.Header().Get("Sec-Websocket-Version"); got != row.wantVersion {
				t.Fatalf("Sec-Websocket-Version = %q, want %q", got, row.wantVersion)
			}
			if got := recorder.Header().Get("Upgrade"); got != row.wantUpgrade {
				t.Fatalf("Upgrade = %q, want %q", got, row.wantUpgrade)
			}
		})
	}
}

func TestDocumentPrivacyHijackBeforeUpgradeWritesMissingDocumentOnDenial(t *testing.T) {
	t.Parallel()
	const process = "proc-a"
	for _, row := range []struct {
		name         string
		cancelBefore bool
		allowed      bool
		wantUpgrade  bool
	}{
		{name: "cancelled context between hijack and 101 writes 404 with process header", cancelBefore: true, allowed: true},
		{name: "revoked access between hijack and 101 writes 404 with process header", allowed: false},
		{name: "live readable socket writes 101 upgrade", allowed: true, wantUpgrade: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			wire := &documentPrivacyWire{}
			recorder := httptest.NewRecorder()
			recorder.Header().Set(docs.ProcessHeader, process)
			privacy := &documentSocketPrivacy{epoch: make(chan struct{}), allowed: row.allowed, read: true, allPublic: true}
			writer := &documentPrivacyWriter{
				ResponseWriter: &documentPrivacyHijackWriter{ResponseRecorder: recorder, conn: wire},
				server:         &server{deps: Deps{System: &store.Store{}}},
				reader:         documentSocketReader{privacy: privacy},
				room:           "room-1",
				ctx:            ctx,
			}
			conn, _, err := writer.Hijack()
			if err != nil {
				t.Fatalf("hijack: %v", err)
			}
			if row.cancelBefore {
				cancel()
			}
			n, err := conn.Write([]byte(documentPrivacyTestUpgrade))
			if row.wantUpgrade {
				if n != len(documentPrivacyTestUpgrade) || err != nil || wire.closed {
					t.Fatalf("write 101: %d, %v, closed=%t; want %d, nil, open", n, err, wire.closed, len(documentPrivacyTestUpgrade))
				}
				if got := wire.String(); got != documentPrivacyTestUpgrade {
					t.Fatalf("upgrade bytes = %q, want %q", got, documentPrivacyTestUpgrade)
				}
				frame := []byte{0x82, 1, 'a'}
				if fn, ferr := conn.Write(frame); fn != len(frame) || ferr != nil {
					t.Fatalf("write frame after upgrade: %d, %v; want %d, nil", fn, ferr, len(frame))
				}
				return
			}
			if n != 0 || !errors.Is(err, net.ErrClosed) || !wire.closed {
				t.Fatalf("refused 101 returned %d, %v, closed=%t; want 0, net.ErrClosed, closed", n, err, wire.closed)
			}
			response, readErr := http.ReadResponse(bufio.NewReader(bytes.NewReader(wire.Bytes())), nil)
			if readErr != nil {
				t.Fatalf("parse HTTP response on hijacked wire %q: %v", wire.String(), readErr)
			}
			defer response.Body.Close()
			body, _ := io.ReadAll(response.Body)
			if response.StatusCode != http.StatusNotFound {
				t.Fatalf("status = %d, want 404; body = %q", response.StatusCode, string(body))
			}
			if string(body) != "document not found\n" {
				t.Fatalf("body = %q, want %q", string(body), "document not found\n")
			}
			if got := response.Header.Get(docs.ProcessHeader); got != process {
				t.Fatalf("%s = %q, want %q", docs.ProcessHeader, got, process)
			}
			if got := response.Header.Get("Content-Type"); got != "text/plain; charset=utf-8" {
				t.Fatalf("Content-Type = %q, want %q", got, "text/plain; charset=utf-8")
			}
			if got := response.Header.Get("X-Content-Type-Options"); got != "nosniff" {
				t.Fatalf("X-Content-Type-Options = %q, want %q", got, "nosniff")
			}
		})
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
