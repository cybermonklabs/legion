// Package natsstream reads the bytes of a NATS connection as nats-server and its clients read them:
// where an operation ends, and what a message's line says. The relays that stand between the two in
// the test kit and in the load harness all read a connection with it.
package natsstream

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

// MaxControlLine is how long a control line may run before a reader gives its stream up.
const MaxControlLine = 1 << 20

// Stream reads what one side of a NATS connection sends as the side that receives it does, one
// operation at a time, and knows whether it stands at the end of one (AtBoundary). FromServer says
// which side it reads, and Announce, when it is set, is the version that Filter puts in the server's
// INFO lines. Connected and Pings are what the client's lines have said so far, and Broken why the
// stream could not be read on.
type Stream struct {
	FromServer bool
	Announce   string
	Connected  bool
	Pings      int64
	Broken     error

	line    []byte
	payload int
}

// AtBoundary reports whether the stream stands between two operations.
func (p *Stream) AtBoundary() bool {
	return p.Broken == nil && len(p.line) == 0 && p.payload == 0
}

// ToBoundary is how many bytes of data, which comes next, reach the end of the operation the stream
// stands in or before, and all of data when its end is not there.
func (p *Stream) ToBoundary(data []byte) int {
	if p.Broken != nil {
		return len(data)
	}
	if p.payload > 0 {
		return min(p.payload, len(data))
	}
	end := bytes.IndexByte(data, '\n')
	if end < 0 {
		return len(data)
	}
	line := append(p.line[:len(p.line):len(p.line)], data[:end+1]...)
	payload, err := payloadAfter(line, p.FromServer)
	if err != nil {
		return len(data)
	}
	return min(end+1+payload, len(data))
}

// Wrote reads piece as the next bytes of the stream.
func (p *Stream) Wrote(piece []byte) {
	p.Lines(piece, func(line []byte) {
		switch operation(line) {
		case "CONNECT":
			p.Connected = true
		case "PING":
			p.Pings++
		}
	})
}

// Lines is Wrote, and gives whole each control line that piece ends.
func (p *Stream) Lines(piece []byte, whole func(line []byte)) {
	for len(piece) > 0 && p.Broken == nil {
		if p.payload > 0 {
			taken := min(p.payload, len(piece))
			p.payload -= taken
			piece = piece[taken:]
			continue
		}
		rest, done := p.read(piece)
		piece = rest
		if !done {
			return
		}
		whole(p.line)
		p.payload, p.Broken = payloadAfter(p.line, p.FromServer)
		p.line = p.line[:0]
	}
}

// Filter reads piece as the next bytes of the stream and answers those to pass on: every operation
// that piece ends but a PONG that drop takes, with Announce in an INFO line.
func (p *Stream) Filter(piece []byte, drop func() bool) []byte {
	var passed []byte
	for len(piece) > 0 {
		if p.Broken != nil {
			return append(passed, piece...)
		}
		if p.payload > 0 {
			taken := min(p.payload, len(piece))
			passed = append(passed, piece[:taken]...)
			p.payload -= taken
			piece = piece[taken:]
			continue
		}
		rest, whole := p.read(piece)
		piece = rest
		if !whole {
			if p.Broken != nil {
				passed = append(passed, p.line...)
				p.line = nil
			}
			return passed
		}
		switch op := operation(p.line); {
		case op == "PONG" && drop():
		case op == "INFO" && p.Announce != "":
			line, err := announced(p.line, p.Announce)
			if err != nil {
				p.Broken = err
				line = p.line
			}
			passed = append(passed, line...)
		default:
			passed = append(passed, p.line...)
			p.payload, p.Broken = payloadAfter(p.line, p.FromServer)
		}
		p.line = p.line[:0]
	}
	return passed
}

func announced(line []byte, version string) ([]byte, error) {
	body := bytes.TrimSpace(line)
	if len(body) < len("INFO") {
		return nil, fmt.Errorf("an INFO line holds no object: %q", line)
	}
	var info map[string]json.RawMessage
	if err := json.Unmarshal(bytes.TrimSpace(body[len("INFO"):]), &info); err != nil {
		return nil, fmt.Errorf("an INFO line's object does not decode: %w: %q", err, line)
	}
	quoted, err := json.Marshal(version)
	if err != nil {
		return nil, err
	}
	info["version"] = quoted
	object, err := json.Marshal(info)
	if err != nil {
		return nil, err
	}
	return append(append([]byte("INFO "), object...), "\r\n"...), nil
}

func (p *Stream) read(piece []byte) ([]byte, bool) {
	end := bytes.IndexByte(piece, '\n')
	if end < 0 {
		p.line = append(p.line, piece...)
		if len(p.line) > MaxControlLine {
			p.Broken = fmt.Errorf("a control line runs past %d bytes", MaxControlLine)
		}
		return nil, false
	}
	p.line = append(p.line, piece[:end+1]...)
	return piece[end+1:], true
}

func operation(line []byte) string {
	fields := bytes.Fields(line)
	if len(fields) == 0 {
		return ""
	}
	return strings.ToUpper(string(fields[0]))
}

func payloadAfter(line []byte, fromServer bool) (int, error) {
	fields := bytes.Fields(line)
	if len(fields) == 0 {
		return 0, nil
	}
	arguments := len(fields) - 1
	switch op := strings.ToUpper(string(fields[0])); {
	case !fromServer && (op == "PUB" || op == "HPUB"):
		_, _, size, err := MessageLine(line)
		if err != nil {
			return 0, err
		}
		return size + len("\r\n"), nil
	case fromServer && op == "MSG":
		if arguments != 3 && arguments != 4 {
			return 0, fmt.Errorf("a MSG line has %d arguments: %q", arguments, line)
		}
	case fromServer && op == "HMSG":
		if arguments != 4 && arguments != 5 {
			return 0, fmt.Errorf("an HMSG line has %d arguments: %q", arguments, line)
		}
	default:
		return 0, nil
	}
	size, ok := MessageSize(fields[len(fields)-1])
	if !ok {
		return 0, fmt.Errorf("a message line's size is not a count of bytes: %q", line)
	}
	return size + len("\r\n"), nil
}

// MessageLine reads a client's whole PUB or HPUB line as nats-server does: where its subject and its
// reply stand in the line, the reply empty where the line names none, and the size of its message
// without the CRLF after it.
func MessageLine(line []byte) (subject, reply [2]int, size int, err error) {
	end := len(line)
	if end > 0 && line[end-1] == '\n' {
		end--
	}
	var fields [5][2]int
	count := 0
	for i := 0; i < end; {
		if blank(line[i]) {
			i++
			continue
		}
		if count == 1 && bytes.LastIndexByte(line[i+1:end], '\r') >= 0 {
			end--
		}
		start := i
		for i < end && !blank(line[i]) {
			i++
		}
		if count < len(fields) {
			fields[count] = [2]int{start, i}
		}
		count++
	}
	operation := line[fields[0][0]:fields[0][1]]
	hpub := isOperation(operation, "HPUB")
	switch {
	case hpub:
		if count != 4 && count != 5 {
			return subject, reply, 0, fmt.Errorf("an HPUB line has %d arguments: %q", count-1, line)
		}
	case isOperation(operation, "PUB"):
		if count != 3 && count != 4 {
			return subject, reply, 0, fmt.Errorf("a PUB line has %d arguments: %q", count-1, line)
		}
	default:
		return subject, reply, 0, fmt.Errorf("a client's message line names neither PUB nor HPUB: %q", line)
	}
	last := fields[count-1]
	size, ok := MessageSize(line[last[0]:last[1]])
	if !ok {
		return subject, reply, 0, fmt.Errorf("a message line's size is not a count of bytes: %q", line)
	}
	if hpub {
		field := fields[count-2]
		headers, valid := MessageSize(line[field[0]:field[1]])
		if !valid {
			return subject, reply, 0, fmt.Errorf("an HPUB line's header size is not a count of bytes: %q", line)
		}
		if headers > size {
			return subject, reply, 0, fmt.Errorf("an HPUB line's %d header bytes are more than its %d bytes in all: %q", headers, size, line)
		}
	}
	if hpub && count == 5 || !hpub && count == 4 {
		reply = fields[2]
	}
	return fields[1], reply, size, nil
}

func isOperation(field []byte, name string) bool {
	return bytes.EqualFold(field, []byte(name))
}

// MessageSize reads one size of a message line, a count of bytes of at most nine digits.
func MessageSize(field []byte) (int, bool) {
	if len(field) > 9 {
		return 0, false
	}
	size := 0
	for _, digit := range field {
		if digit < '0' || digit > '9' {
			return 0, false
		}
		size = size*10 + int(digit-'0')
	}
	return size, true
}

func blank(b byte) bool { return b == ' ' || b == '\t' }
