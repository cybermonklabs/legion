package setunset

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// The startup codes the diagnostic names beside sslRequestCode and gssEncRequestCode: a
// CancelRequest's, and the two protocol versions of a startup message, 3.0 and 3.2. A
// CancelRequest is its length, its code, a process id and a key of 4 bytes in protocol 3.0 and of
// up to 256 in 3.2, so 16 to 268 bytes in all, as pgproto3 reads one.
const (
	cancelRequestCode     = 80877102
	cancelRequestShortest = 16
	cancelRequestLongest  = 268
	protocolVersion30     = 196608
	protocolVersion32     = 196610
)

// connectionDiagnostic is what the proxy observed of one connection apart from its records: the
// code, class and length of each startup packet; whether it dialed upstream and forwarded the
// startup packet; the count of each type of the whole frontend and backend messages, by the type's
// byte in decimal; each authentication status code the server sent, and whether it sent
// AuthenticationOk and a ReadyForQuery of a valid status; and how each read, write and close
// ended (Ends), a short or malformed frame among them. It holds no message body, no startup
// parameter, no password, no key and no address but loopback ports. Of a session the server
// refused after authentication alone, the proxy keeps the values of the startup message's database
// and user parameters and each ErrorResponse's SQLSTATE and message, not here but as the
// connection's records (recordRefusal), which the comparison reads; TrafficClass then says
// refused_after_authentication, and RecordCount counts those records. No comparison reads the
// diagnostic, and nothing in it takes a connection out of one: every other connection that sent
// no statement is compared as an empty sequence whatever it says here, and its RecordCount is 0.
//
// StartupComplete says a whole non-probe startup packet was read, not that the server accepted it.
// RecordCount is final only where HandlerComplete is true. FrontendFinished says session.finish
// ran, which it does after a truncated frame too; UnfinishedCopy and PendingUnexecutedBinds are
// what it found. logProxyDiagnostics fills SessionState, TrafficClass and CompletionState from the
// rest as it logs them.
type connectionDiagnostic struct {
	ID                     int
	ClientPort             int
	ProxyPort              int
	Loopback               bool
	Startup                []startupDiagnostic
	StartupClass           string
	StartupComplete        bool
	StartupForwarded       bool
	UpstreamDial           bool
	UpstreamConnected      bool
	FrontendTypes          map[string]uint64
	BackendTypes           map[string]uint64
	AuthenticationStatus   map[uint32]uint64
	AuthenticationOK       bool
	ReadyForQuery          bool
	Terminate              bool
	FrontendFinished       bool
	HandlerComplete        bool
	Incomplete             bool
	MalformedRecords       uint64
	UnfinishedCopy         bool
	PendingUnexecutedBinds int
	RecordCount            int
	CompletionState        string
	SessionState           string
	TrafficClass           string
	Ends                   []diagnosticEnd
	frontend               [256]uint64
	backend                [256]uint64
	refused                bool
}

// startupDiagnostic is one startup packet the proxy read, by its code, the class of that code,
// whether it was read whole, and the bytes read of it.
type startupDiagnostic struct {
	Code     uint32
	Class    string
	Complete bool
	Length   int
}

// diagnosticEnd is how one read, write or close of a connection ended: the stage it was, the class
// of its error (diagnosticError) or "malformed", and the bytes it moved.
type diagnosticEnd struct {
	Stage string
	Class string
	Bytes int
}

// diagnosticPort is address's port where it is a loopback TCP address, and whether it is one.
func diagnosticPort(address net.Addr) (int, bool) {
	tcp, ok := address.(*net.TCPAddr)
	if !ok || !tcp.IP.IsLoopback() {
		return 0, false
	}
	return tcp.Port, true
}

// diagnosticError is the class of err, never its text, which can hold an address.
func diagnosticError(err error) string {
	switch {
	case err == nil:
		return "complete"
	case errors.Is(err, io.EOF):
		return "eof"
	case errors.Is(err, io.ErrUnexpectedEOF):
		return "short_read"
	case errors.Is(err, net.ErrClosed):
		return "closed"
	case errors.Is(err, syscall.ECONNRESET):
		return "reset"
	case errors.Is(err, syscall.EPIPE):
		return "broken_pipe"
	default:
		var network net.Error
		if errors.As(err, &network) && network.Timeout() {
			return "timeout"
		}
		return "other_io"
	}
}

// diagnosticEnd notes how stage ended, err and the count of bytes it moved, and whether that end
// leaves the connection's framing incomplete.
func (c *connection) diagnosticEnd(stage string, err error, count int, incomplete bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.diagnostic.Ends = append(c.diagnostic.Ends, diagnosticEnd{stage, diagnosticError(err), count})
	c.diagnostic.Incomplete = c.diagnostic.Incomplete || incomplete
}

// diagnosticMalformed notes a length at stage that no packet or message has.
func (c *connection) diagnosticMalformed(stage string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.diagnostic.Ends = append(c.diagnostic.Ends, diagnosticEnd{Stage: stage, Class: "malformed"})
	c.diagnostic.Incomplete = true
}

// diagnosticStartup notes the code and length of a startup packet, of which the proxy read packet,
// whole where complete, and a probe or CancelRequest of a length no client sends as malformed. It
// keeps no byte after the code.
func (c *connection) diagnosticStartup(packet []byte, complete bool) {
	if len(packet) < 8 {
		return
	}
	code := binary.BigEndian.Uint32(packet[4:8])
	class := "unknown"
	switch code {
	case sslRequestCode:
		class = "ssl_probe"
	case gssEncRequestCode:
		class = "gss_probe"
	case cancelRequestCode:
		class = "cancel_request"
	case protocolVersion30, protocolVersion32:
		class = "normal_startup"
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.diagnostic.Startup = append(c.diagnostic.Startup, startupDiagnostic{Code: code, Class: class, Complete: complete, Length: len(packet)})
	if complete && (class == "ssl_probe" || class == "gss_probe") && len(packet) != 8 ||
		complete && class == "cancel_request" && (len(packet) < cancelRequestShortest || len(packet) > cancelRequestLongest) {
		c.diagnostic.Ends = append(c.diagnostic.Ends, diagnosticEnd{Stage: "startup-shape", Class: "malformed"})
		c.diagnostic.Incomplete = true
	}
	if class != "ssl_probe" && class != "gss_probe" {
		c.diagnostic.StartupClass = class
		c.diagnostic.StartupComplete = complete
	}
}

// diagnosticFrontend counts one whole frontend message of type kind.
func (c *connection) diagnosticFrontend(kind byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.diagnostic.frontend[kind]++
	c.diagnostic.Terminate = c.diagnostic.Terminate || kind == 'X'
}

// diagnosticFinishSession notes what s leaves at the connection's end, COPY data no CopyDone or
// CopyFail ended and each portal never executed, and then runs s.finish, which records them.
func (c *connection) diagnosticFinishSession(s *session) {
	c.mu.Lock()
	c.diagnostic.UnfinishedCopy = s.copying
	for _, portal := range s.portals {
		if !portal.executed {
			c.diagnostic.PendingUnexecutedBinds++
		}
	}
	c.mu.Unlock()
	s.finish()
	c.mu.Lock()
	c.diagnostic.FrontendFinished = true
	c.mu.Unlock()
}

// diagnosticFinish notes that the proxy's handler of the connection returned, and then records the
// connection where it is a session the server refused after authentication (recordRefusal).
func (c *connection) diagnosticFinish() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.diagnostic.HandlerComplete = true
	c.recordRefusal()
}

// diagnosticServerWriter is the client as the server's bytes are copied to it: it reads the
// server's message framing from each chunk and then writes that chunk to the client in one Write,
// unchanged, buffering and splitting nothing. It keeps only the header of the message it is in,
// the four bytes of an authentication status and, from AuthenticationOk until a ReadyForQuery,
// the body of each ErrorResponse of no more than refusalBodyLimit bytes, of which the connection
// keeps the SQLSTATE and message alone (refusal.keepError); and it stops reading the framing,
// while it goes on writing, at a length no message has.
type diagnosticServerWriter struct {
	io.Writer
	c         *connection
	header    [5]byte
	headerN   int
	remaining uint32
	bodySize  uint32
	status    [4]byte
	statusN   int
	ready     bool
	keeping   bool
	errorBody []byte
	disabled  bool
}

// Write notes the framing of data and writes data to the client.
func (w *diagnosticServerWriter) Write(data []byte) (int, error) {
	w.observe(data)
	n, err := w.Writer.Write(data)
	if err != nil {
		w.c.diagnosticEnd("server-client-write", err, n, true)
	}
	return n, err
}

// observe counts each server message data ends, reading its framing on from the messages earlier
// chunks began, and hands the connection's refusal each ErrorResponse body it kept, once whole.
func (w *diagnosticServerWriter) observe(data []byte) {
	w.c.mu.Lock()
	defer w.c.mu.Unlock()
	d := &w.c.diagnostic
	for len(data) > 0 && !w.disabled {
		if w.headerN < len(w.header) {
			n := copy(w.header[w.headerN:], data)
			w.headerN += n
			data = data[n:]
			if w.headerN < len(w.header) {
				continue
			}
			length := binary.BigEndian.Uint32(w.header[1:])
			if length < 4 {
				d.Ends = append(d.Ends, diagnosticEnd{Stage: "server-frame-length", Class: "malformed"})
				d.Incomplete, w.disabled = true, true
				return
			}
			w.remaining, w.bodySize = length-4, length-4
			w.statusN, w.ready = 0, false
			w.keeping = w.header[0] == 'E' && d.AuthenticationOK && d.backend['Z'] == 0
			if w.keeping && w.bodySize > refusalBodyLimit {
				w.c.refusal.unreadable, w.keeping = true, false
			}
			w.errorBody = w.errorBody[:0]
		}
		n := int(min(uint64(len(data)), uint64(w.remaining)))
		if w.header[0] == 'R' && w.statusN < len(w.status) {
			w.statusN += copy(w.status[w.statusN:], data[:n])
		}
		if w.header[0] == 'Z' && w.bodySize == 1 && n == 1 {
			w.ready = data[0] == 'I' || data[0] == 'T' || data[0] == 'E'
		}
		if w.keeping {
			w.errorBody = append(w.errorBody, data[:n]...)
		}
		data = data[n:]
		w.remaining -= uint32(n)
		if w.remaining != 0 {
			continue
		}
		d.backend[w.header[0]]++
		if w.keeping {
			w.c.refusal.keepError(w.errorBody)
			w.keeping = false
		}
		if w.header[0] == 'R' {
			if w.statusN == len(w.status) {
				code := binary.BigEndian.Uint32(w.status[:])
				if d.AuthenticationStatus == nil {
					d.AuthenticationStatus = map[uint32]uint64{}
				}
				d.AuthenticationStatus[code]++
				d.AuthenticationOK = d.AuthenticationOK || code == 0 && w.bodySize == 4
			} else {
				d.Ends = append(d.Ends, diagnosticEnd{Stage: "server-auth-status", Class: "malformed"})
				d.Incomplete = true
			}
		}
		if w.header[0] == 'Z' {
			d.ReadyForQuery = d.ReadyForQuery || w.ready
			if !w.ready {
				d.Ends = append(d.Ends, diagnosticEnd{Stage: "server-ready-status", Class: "malformed"})
				d.Incomplete = true
			}
		}
		w.headerN = 0
	}
}

// finish notes how the copy from the server ended, err as io.Copy answered it, and where in the
// server's framing.
func (w *diagnosticServerWriter) finish(err error) {
	stage := "server-frame-boundary"
	if w.headerN != 0 {
		stage = "server-frame-header"
		if w.headerN == len(w.header) {
			stage = "server-frame-body"
		}
	}
	// io.Copy reports nil on EOF. The writer records write errors separately.
	if err == nil {
		err = io.EOF
	}
	w.c.diagnosticEnd(stage, err, w.headerN, w.headerN != 0 || w.disabled)
}

// diagnosticTypeCounts is each message type counts holds, by its byte in decimal, with its count.
func diagnosticTypeCounts(counts *[256]uint64) map[string]uint64 {
	result := map[string]uint64{}
	for kind, count := range counts {
		if count != 0 {
			result[strconv.Itoa(kind)] = count
		}
	}
	return result
}

// logProxyDiagnostics logs, for each connection p accepted and in its order, its line of
// diagnosticLines. It logs every connection, those that sent no statement among them, and changes
// nothing the comparison reads.
func logProxyDiagnostics(t *testing.T, mode string, proxyID int, p *proxy) {
	t.Helper()
	for _, line := range diagnosticLines(mode, proxyID, p) {
		t.Log(line)
	}
}

// diagnosticLines is, for each connection p accepted and in its order, one line
// "setunset diag connection: mode=<mode> proxy=<proxyID> <JSON>" of what p observed of it
// (connectionDiagnostic).
func diagnosticLines(mode string, proxyID int, p *proxy) []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	lines := make([]string, 0, len(p.connections))
	for _, c := range p.connections {
		c.mu.Lock()
		d := &c.diagnostic
		d.RecordCount = len(c.records)
		d.Incomplete = d.Incomplete || !d.HandlerComplete
		d.FrontendTypes = diagnosticTypeCounts(&d.frontend)
		d.BackendTypes = diagnosticTypeCounts(&d.backend)
		// Marshal under the lock: a bound failure can leave a handler running.
		d.SessionState = "not_established_by_capture"
		if d.StartupClass == "normal_startup" && d.AuthenticationOK && d.ReadyForQuery {
			d.SessionState = "authenticated_ready_observed"
		}
		if d.StartupClass == "" {
			d.StartupClass = "unknown"
			if len(d.Startup) > 0 && !d.Incomplete {
				d.StartupClass = "ssl_gss_probes_only"
			}
		}
		d.TrafficClass = "no_complete_frontend_messages"
		if len(d.FrontendTypes) > 0 {
			d.TrafficClass = "control_auth_or_unknown_only"
		}
		if d.RecordCount > 0 {
			d.TrafficClass = "recorded_operations"
		}
		if d.refused {
			d.TrafficClass = "refused_after_authentication"
		}
		d.CompletionState = "framing_observation_ended"
		switch {
		case !d.HandlerComplete:
			d.CompletionState = "handler_incomplete"
		case d.Incomplete:
			d.CompletionState = "incomplete_or_malformed_framing"
		case d.MalformedRecords != 0:
			d.CompletionState = "malformed_frontend_body"
		case len(d.Startup) == 0:
			d.CompletionState = "startup_not_observed"
		}
		encoded, err := json.Marshal(d)
		c.mu.Unlock()
		if err != nil {
			lines = append(lines, fmt.Sprintf("setunset diag connection: mode=%s proxy=%d class=metadata_encoding_unknown", mode, proxyID))
			continue
		}
		lines = append(lines, fmt.Sprintf("setunset diag connection: mode=%s proxy=%d %s", mode, proxyID, encoded))
	}
	return lines
}

// diagnosticRecordMalformed is whether record is session.malformed's record of a message that
// does not read as its kind is written.
func diagnosticRecordMalformed(record string) bool {
	return strings.HasPrefix(record, "malformed ")
}
