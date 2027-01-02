package main

import (
	"bufio"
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
	in := bufio.NewReader(from)
	for {
		line, err := in.ReadString('\n')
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
