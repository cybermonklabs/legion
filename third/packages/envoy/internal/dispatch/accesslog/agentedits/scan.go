// Package agentedits reads the lines of Dispatch's log that the agent edit measurement counts.
//
// A line of the log names callers, addresses and user agents. A Line holds none of them, and a
// refusal names only the number of the line that could not be read, so no output of the
// measurement carries one.
package agentedits

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/dispatchlog"
)

// AgentEditMessage is the message of the line that a committed agent edit writes.
const AgentEditMessage = "dispatch: agent edit"

const maxLineBytes = 1 << 20

var errNoServerLine = errors.New("it is no line of the server's log")

// Line is what the measurement keeps of one line of the log. Path is a request's own path, and
// warm or cold on the line of an agent edit. At is the end of the request, so its start is At less
// Elapsed. A field that the line does not carry is zero.
type Line struct {
	At          time.Time
	Message     string
	Method      string
	Route       string
	Path        string
	CallerKind  string
	Status      int
	Elapsed     time.Duration
	WholeCauses string
}

// Read hands each line of r to each, in order. It passes over a blank line. A line that is no
// line of the server's log ends the read: a partial log would give a partial count.
func Read(r io.Reader, each func(Line)) error {
	lines := bufio.NewScanner(r)
	lines.Buffer(make([]byte, 0, bufio.MaxScanTokenSize), maxLineBytes)
	at := 0
	for lines.Scan() {
		at++
		text := strings.TrimSpace(lines.Text())
		if text == "" {
			continue
		}
		line, err := scan(text)
		if err != nil {
			return fmt.Errorf("line %d: %w", at, err)
		}
		each(line)
	}
	if err := lines.Err(); err != nil {
		return fmt.Errorf("line %d: %w", at+1, err)
	}
	return nil
}

func scan(text string) (Line, error) {
	read := dispatchlog.TextLine
	if strings.HasPrefix(text, "{") {
		read = dispatchlog.CloudLineOrPayload
	}
	fields, err := read(text)
	if err != nil {
		return Line{}, errNoServerLine
	}
	value := func(name string) string {
		text, _ := fields.Field(name)
		return text
	}
	line := Line{
		Message: fields.Message, Method: value("method"), Route: value("route"), Path: value("path"),
		CallerKind: value("caller_kind"), WholeCauses: value("whole_causes"),
	}
	if line.At, err = time.Parse(time.RFC3339, value("time")); err != nil {
		return Line{}, errors.New("its time is no RFC 3339 time")
	}
	if line.Status, err = number(value("status")); err != nil {
		return Line{}, errors.New("its status is no number")
	}
	elapsed, err := number(value("elapsed_ms"))
	if err != nil {
		return Line{}, errors.New("its elapsed_ms is no number")
	}
	line.Elapsed = time.Duration(elapsed) * time.Millisecond
	return line, nil
}

func number(text string) (int, error) {
	if text == "" {
		return 0, nil
	}
	return strconv.Atoi(text)
}
