package main

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"strings"
	"time"
)

// outcome is how one top-level test of a process ended.
type outcome struct {
	started bool
	failed  bool
	word    string
	took    time.Duration
}

// The words of an outcome that no line of the test binary gives.
const (
	wordRunning = "the process ended while it ran"
	wordPaused  = "the process ended before it went on"
)

// What a test binary says at the end of its tests.
const (
	allPassed  = "PASS"
	someFailed = "FAIL"
)

// The bytes that a test binary run with -test.v=test2json adds to its output: before each line that the testing package writes, and
// before and after the text of an error. Where a test logs one of them, the testing package puts escaped before it.
const (
	frame      = 0x16
	errorBegin = 0x0f
	errorEnd   = 0x0e
	escaped    = 0x1b
)

// read follows what such a binary prints, and copies it without these bytes. A test that prints or logs a line of the same words, or
// ends its output in the middle of a line, changes nothing here. It calls paused as a test calls t.Parallel. verdict is PASS
// or FAIL where the binary came to the end of its tests, and else empty.
func read(from io.Reader, copyTo io.Writer, paused func()) (tests map[string]outcome, verdict string) {
	tests = map[string]outcome{}
	in := bufio.NewReaderSize(from, 64<<10)
	var held []byte
	for {
		piece, err := in.ReadSlice('\n')
		held = append(held, piece...)
		if err == bufio.ErrBufferFull {
			if len(held) >= longest {
				cut := cutOf(held)
				plain, _ := unmarked(string(held[:cut]))
				_, _ = io.WriteString(copyTo, plain)
				held = append(held[:0], held[cut:]...)
			}
			continue
		}
		line := string(held)
		held = held[:0]
		plain, at := unmarked(line)
		if at >= 0 {
			said := strings.TrimSpace(plain[at:])
			note(tests, said)
			if said == allPassed || said == someFailed {
				verdict = said
			}
			if strings.HasPrefix(said, "=== PAUSE ") {
				paused()
			}
		}
		_, _ = io.WriteString(copyTo, plain)
		if err != nil {
			return tests, verdict
		}
	}
}

// longest is how much of one line read holds at most.
const longest = 1 << 20

// cutOf says how much of the begin of a long line can be copied before its end is there: all up to the last words of the testing package, which can
// begin in the middle of a line, and never the first half of a byte that is put in two.
func cutOf(line []byte) int {
	cut := len(line)
	if i := bytes.LastIndexByte(line, frame); i > 0 {
		cut = i
	}
	escapes := 0
	for cut > escapes && line[cut-1-escapes] == escaped {
		escapes++
	}
	return cut - escapes%2
}

// ends holds the begin and the end of what is written to it.
type ends struct {
	begin, end []byte
	// all is how many bytes were written.
	all int
}

// most is how much ends holds of each of the two.
const most = 1 << 20

func (e *ends) Write(text []byte) (int, error) {
	n := len(text)
	e.all += n
	if room := most - len(e.begin); room > 0 {
		k := min(room, len(text))
		e.begin, text = append(e.begin, text[:k]...), text[k:]
	}
	if e.end = append(e.end, text[max(0, len(text)-most):]...); len(e.end) > 2*most {
		e.end = append(e.end[:0], e.end[len(e.end)-most:]...)
	}
	return n, nil
}

func (e *ends) String() string {
	end := e.end[max(0, len(e.end)-most):]
	if left := e.all - len(e.begin) - len(end); left > 0 {
		return fmt.Sprintf("%s\n... %d bytes that the tests printed are left out here ...\n%s", e.begin, left, end)
	}
	return string(e.begin) + string(end)
}

// unmarked gives a line as go test prints it, and where in it the words of the testing package begin, or -1.
func unmarked(line string) (plain string, at int) {
	out := make([]byte, 0, len(line))
	at = -1
	for i := 0; i < len(line); i++ {
		switch line[i] {
		case escaped:
			if i+1 < len(line) && strings.IndexByte("\x16\x0f\x0e\x1b", line[i+1]) >= 0 {
				i++
			}
		case frame:
			if at < 0 {
				at = len(out)
			}
			continue
		case errorBegin, errorEnd:
			continue
		}
		out = append(out, line[i])
	}
	return string(out), at
}

func note(tests map[string]outcome, line string) {
	verb, rest, _ := strings.Cut(strings.TrimLeft(line, "=- "), " ")
	name, took, _ := strings.Cut(strings.TrimSpace(rest), " ")
	if name == "" || strings.Contains(name, "/") {
		return
	}
	t := tests[name]
	switch strings.TrimSuffix(verb, ":") {
	case "RUN", "CONT":
		t.started, t.word = true, wordRunning
	case "PAUSE":
		t.word = wordPaused
	case "PASS":
		t.word = "pass"
	case "FAIL":
		t.failed = true
	case "SKIP":
		t.word = "skip"
	default:
		return
	}
	// A name can run twice in one process, and a failure stays one.
	if t.failed {
		t.word = "fail"
	}
	if d, err := time.ParseDuration(strings.Trim(took, "()")); err == nil {
		t.took = d
	}
	tests[name] = t
}
