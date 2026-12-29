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

// read follows what a test binary run with -test.v=test2json prints. That form puts the byte 0x16 before
// each line that the testing package writes, so a test that prints a line of the same words, or ends
// its output in the middle of a line, changes nothing here.
func read(from io.Reader, copyTo io.Writer) map[string]outcome {
	tests := map[string]outcome{}
	in := bufio.NewReader(from)
	for {
		line, err := in.ReadString('\n')
		if _, framed, ok := strings.Cut(line, "\x16"); ok {
			note(tests, strings.TrimSpace(framed))
		}
		_, _ = io.WriteString(copyTo, strings.ReplaceAll(line, "\x16", ""))
		if err != nil {
			return tests
		}
	}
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
