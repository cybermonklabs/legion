package envoyload

// wire.go reads a captured NATS client-protocol byte stream: the bytes a raw socket received from
// a server or sent to one, as spike/raw-request.py, spike/observe.py and spike/pull-ack.py wrote
// them to testdata/captured/taps/server-<n>/*.wire, and as a tee on a client's own connection
// records them (transport_errors_capture_test.go). Every frame keeps its byte offset and length in
// the stream, so an observation built on it names the bytes it came from. ObserveRawRequest
// (denial_logs.go) reads a raw request capture through ReadWire, and a reader of any other capture
// of these streams takes it too; api_audit.go's readAuditWire keeps its own loop, which reads the
// audit advisories alone.

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// WireOp is the operation of one frame of the NATS client protocol.
type WireOp string

// The operations of the NATS client protocol (docs.nats.io, "Client Protocol"): what a server
// sends a client (INFO, MSG, HMSG, +OK, -ERR, PING, PONG) and what a client sends a server
// (CONNECT, PUB, HPUB, SUB, UNSUB, PING, PONG).
const (
	WireInfo    WireOp = "INFO"
	WireConnect WireOp = "CONNECT"
	WirePub     WireOp = "PUB"
	WireHPub    WireOp = "HPUB"
	WireSub     WireOp = "SUB"
	WireUnsub   WireOp = "UNSUB"
	WireMsg     WireOp = "MSG"
	WireHMsg    WireOp = "HMSG"
	WireOK      WireOp = "+OK"
	WireErr     WireOp = "-ERR"
	WirePing    WireOp = "PING"
	WirePong    WireOp = "PONG"
)

// maxWirePayload bounds a frame's declared size: nats-server's default max_pending, 64 MiB
// (MAX_PENDING_SIZE), which its max_payload may not exceed (server.go), so a larger size is a
// damaged capture and never a size to allocate.
const maxWirePayload = 64 << 20

// wireCRLF ends every control line, every payload and the header block's lines.
var wireCRLF = []byte("\r\n")

// WireHeaderField is one field of a message's header block, as the block writes it.
type WireHeaderField struct {
	Name  string
	Value string
}

// WireHeader is a message's header block (HPUB, HMSG). Version is its status line's first word
// (NATS/1.0); Status and Description are the code and text a status message carries on that line
// (`NATS/1.0 503` for no responders, `NATS/1.0 404 Message Not Found` for a direct get of no
// message), Status 0 where the line carries no code. Fields are the block's fields in its order.
type WireHeader struct {
	Version     string
	Status      int
	Description string
	Fields      []WireHeaderField
}

// Value is the value of the first field named name, written exactly so, and whether there is one.
func (h *WireHeader) Value(name string) (string, bool) {
	if h == nil {
		return "", false
	}
	for _, f := range h.Fields {
		if f.Name == name {
			return f.Value, true
		}
	}
	return "", false
}

// WireFrame is one frame of a NATS client-protocol stream. Offset is the stream byte its control
// line begins at and Length its bytes up to and including its last CRLF, so stream[Offset:
// Offset+Length] is the frame. Line is the control line without its CRLF. The other fields are
// the frame's arguments, each set only by the operations that carry it: JSON (INFO, CONNECT);
// Subject (PUB, HPUB, SUB, MSG, HMSG); Reply (PUB, HPUB, MSG, HMSG, "" where the frame has none);
// Queue (SUB); SID (SUB, UNSUB, MSG, HMSG); MaxMsgs (UNSUB, 0 where absent); Error (-ERR, without
// its quotes); Header (HPUB, HMSG); Payload (PUB, HPUB, MSG, HMSG, the bytes after the header
// block).
type WireFrame struct {
	Op      WireOp
	Offset  int64
	Length  int64
	Line    string
	JSON    string
	Subject string
	Reply   string
	Queue   string
	SID     string
	MaxMsgs int
	Error   string
	Header  *WireHeader
	Payload []byte
}

// WireServerInfo is what an INFO frame tells its client: the server's id for this process
// (server_id, the ID line of its log's start banner), its name, and the id the server gave the
// connection (client_id, the cid of the server's log lines about it).
type WireServerInfo struct {
	ServerID   string `json:"server_id"`
	ServerName string `json:"server_name"`
	Version    string `json:"version"`
	ClientID   uint64 `json:"client_id"`
	Headers    bool   `json:"headers"`
	JetStream  bool   `json:"jetstream"`
}

// ServerInfo reads an INFO frame's JSON.
func (f WireFrame) ServerInfo() (WireServerInfo, error) {
	if f.Op != WireInfo {
		return WireServerInfo{}, fmt.Errorf("envoyload: wire offset %d: a %s frame is no INFO", f.Offset, f.Op)
	}
	var info WireServerInfo
	if err := json.Unmarshal([]byte(f.JSON), &info); err != nil {
		return WireServerInfo{}, fmt.Errorf("envoyload: wire offset %d: the INFO does not read: %w", f.Offset, err)
	}
	return info, nil
}

// WireError is a stream that does not read on from Offset, the first byte of the frame that fails.
// Partial is a stream that ends inside that frame, a capture cut short; otherwise the frame is
// malformed. Err is the reader's own error where reading failed.
type WireError struct {
	Offset  int64
	Partial bool
	Reason  string
	Err     error
}

func (e *WireError) Error() string {
	if e.Partial {
		return fmt.Sprintf("envoyload: wire offset %d: the stream ends inside a frame: %s", e.Offset, e.Reason)
	}
	return fmt.Sprintf("envoyload: wire offset %d: %s", e.Offset, e.Reason)
}

func (e *WireError) Unwrap() error { return e.Err }

// WireReader reads the frames of one stream in order. After a frame that fails, every Next returns
// that frame's error again.
type WireReader struct {
	r      *bufio.Reader
	offset int64
	err    error
}

// NewWireReader reads the frames of the stream r holds from its first byte.
func NewWireReader(r io.Reader) *WireReader {
	return &WireReader{r: bufio.NewReaderSize(r, 64<<10)}
}

// Next is the stream's next frame. It returns io.EOF where the stream ends between frames, and a
// *WireError for a frame that is malformed or cut short.
func (w *WireReader) Next() (WireFrame, error) {
	if w.err != nil {
		return WireFrame{}, w.err
	}
	frame, err := w.next()
	if err != nil {
		w.err = err
	}
	return frame, err
}

// ReadWire reads every frame of the stream r holds. Where a frame is malformed or the stream ends
// inside one, it returns the frames before it and that frame's *WireError: a capture cut short is
// reported at its last frame's offset, never read as a capture that ends one frame earlier.
func ReadWire(r io.Reader) ([]WireFrame, error) {
	wr := NewWireReader(r)
	var frames []WireFrame
	for {
		frame, err := wr.Next()
		if err == io.EOF {
			return frames, nil
		}
		if err != nil {
			return frames, err
		}
		frames = append(frames, frame)
	}
}

func (w *WireReader) next() (WireFrame, error) {
	start := w.offset
	line, err := w.r.ReadBytes('\n')
	w.offset += int64(len(line))
	if err != nil {
		if err != io.EOF {
			return WireFrame{}, &WireError{Offset: start, Reason: "the stream does not read", Err: err}
		}
		if len(line) == 0 {
			return WireFrame{}, io.EOF
		}
		return WireFrame{}, &WireError{Offset: start, Partial: true, Reason: fmt.Sprintf("the control line %q has no CRLF", line)}
	}
	body, ok := bytes.CutSuffix(line, wireCRLF)
	if !ok {
		return WireFrame{}, &WireError{Offset: start, Reason: fmt.Sprintf("the control line %q ends in a bare LF, not CRLF", line)}
	}
	frame := WireFrame{Offset: start, Line: string(body)}
	malformed := func(format string, args ...any) (WireFrame, error) {
		return WireFrame{}, &WireError{Offset: start, Reason: fmt.Sprintf("%q: ", frame.Line) + fmt.Sprintf(format, args...)}
	}
	op, rest := frame.Line, ""
	if i := strings.IndexAny(frame.Line, " \t"); i >= 0 {
		op, rest = frame.Line[:i], frame.Line[i:]
	}
	args := strings.FieldsFunc(rest, func(r rune) bool { return r == ' ' || r == '\t' })
	// header and total are the sizes of the frame's header block and of its header block and
	// payload together; total is -1 for a frame with no payload.
	header, total := 0, -1
	switch frame.Op = WireOp(strings.ToUpper(op)); frame.Op {
	case WireInfo, WireConnect:
		if frame.JSON = strings.TrimSpace(rest); frame.JSON == "" {
			return malformed("%s carries no JSON", frame.Op)
		}
	case WireOK, WirePing, WirePong:
		if len(args) != 0 {
			return malformed("%s takes no arguments", frame.Op)
		}
	case WireErr:
		text := strings.TrimSpace(rest)
		if unquoted, ok := strings.CutPrefix(text, "'"); ok {
			if text, ok = strings.CutSuffix(unquoted, "'"); !ok {
				return malformed("the error's quote does not close")
			}
		}
		frame.Error = text
	case WireSub:
		switch len(args) {
		case 2:
			frame.Subject, frame.SID = args[0], args[1]
		case 3:
			frame.Subject, frame.Queue, frame.SID = args[0], args[1], args[2]
		default:
			return malformed("SUB takes a subject, a queue group and a sid")
		}
	case WireUnsub:
		if len(args) != 1 && len(args) != 2 {
			return malformed("UNSUB takes a sid and a message count")
		}
		frame.SID = args[0]
		if len(args) == 2 {
			n, err := strconv.Atoi(args[1])
			if err != nil || n < 0 {
				return malformed("the message count %q is no count", args[1])
			}
			frame.MaxMsgs = n
		}
	case WirePub, WireHPub, WireMsg, WireHMsg:
		// The arguments are the subject, the sid of a server's MSG or HMSG, the reply subject
		// where there is one, the header block's size of an HPUB or HMSG, then the size.
		fixed, sizes := 1, 1
		if frame.Op == WireMsg || frame.Op == WireHMsg {
			fixed = 2
		}
		if frame.Op == WireHPub || frame.Op == WireHMsg {
			sizes = 2
		}
		if len(args) != fixed+sizes && len(args) != fixed+sizes+1 {
			return malformed("%s takes %d or %d arguments", frame.Op, fixed+sizes, fixed+sizes+1)
		}
		frame.Subject = args[0]
		if fixed == 2 {
			frame.SID = args[1]
		}
		if len(args) == fixed+sizes+1 {
			frame.Reply = args[fixed]
		}
		var err error
		if total, err = wireSize(args[len(args)-1]); err != nil {
			return malformed("%v", err)
		}
		if sizes == 2 {
			if header, err = wireSize(args[len(args)-2]); err != nil {
				return malformed("%v", err)
			}
			if header == 0 || header > total {
				return malformed("a header block of %d bytes in %d", header, total)
			}
		}
	default:
		return malformed("%q is no operation of the NATS client protocol", op)
	}
	if total >= 0 {
		data := make([]byte, total+len(wireCRLF))
		n, err := io.ReadFull(w.r, data)
		w.offset += int64(n)
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return WireFrame{}, &WireError{Offset: start, Partial: true, Reason: fmt.Sprintf("%q declares %d bytes and %d follow", frame.Line, total, n)}
		}
		if err != nil {
			return WireFrame{}, &WireError{Offset: start, Reason: "the stream does not read", Err: err}
		}
		if !bytes.Equal(data[total:], wireCRLF) {
			return malformed("the %d bytes it declares are not followed by CRLF", total)
		}
		if header > 0 {
			if frame.Header, err = parseWireHeader(data[:header]); err != nil {
				return malformed("%v", err)
			}
		}
		frame.Payload = data[header:total:total]
	}
	frame.Length = w.offset - start
	return frame, nil
}

// wireSize reads a frame's declared size.
func wireSize(field string) (int, error) {
	n, err := strconv.Atoi(field)
	if err != nil || n < 0 || n > maxWirePayload {
		return 0, fmt.Errorf("the size %q is not between 0 and %d", field, maxWirePayload)
	}
	return n, nil
}

// parseWireHeader reads a header block: a status line NATS/1.0 with an optional three-digit code
// and description, a "Name: value" line for each field, then an empty line.
func parseWireHeader(block []byte) (*WireHeader, error) {
	text, ok := strings.CutSuffix(string(block), "\r\n\r\n")
	if !ok {
		return nil, fmt.Errorf("the header block %q does not end in an empty line", block)
	}
	lines := strings.Split(text, "\r\n")
	version, status, _ := strings.Cut(lines[0], " ")
	if !strings.HasPrefix(version, "NATS/") {
		return nil, fmt.Errorf("the header block's status line %q is not NATS/<version>", lines[0])
	}
	h := &WireHeader{Version: version}
	if status = strings.TrimLeft(status, " "); status != "" {
		code, description, _ := strings.Cut(status, " ")
		n, err := strconv.Atoi(code)
		if err != nil || len(code) != 3 {
			return nil, fmt.Errorf("the status line %q has no three-digit code", lines[0])
		}
		h.Status, h.Description = n, strings.TrimSpace(description)
	}
	for _, line := range lines[1:] {
		name, value, ok := strings.Cut(line, ":")
		if !ok || strings.TrimSpace(name) == "" {
			return nil, fmt.Errorf("the header line %q is not Name: value", line)
		}
		h.Fields = append(h.Fields, WireHeaderField{Name: name, Value: strings.TrimSpace(value)})
	}
	return h, nil
}
