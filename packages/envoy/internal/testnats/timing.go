//go:build unix

package testnats

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// The timing lines of the services pilot: each part of a server's start is one JSON object
// {"service": "nats", "part": …, "seconds": …, "pid": …} on a line of its own, appended to
// services-start.jsonl in the directory where Bazel keeps a test's undeclared outputs
// ($TEST_UNDECLARED_OUTPUTS_DIR, which each CI job's bazel-bep-* artifact keeps), and written
// nowhere when that directory is not set, as under a plain go test. The Postgres launcher writes
// its own parts to the same file in the same shape (bazel/postgres/pg_server.sh), and the pilot's
// reader sums each test target's parts. pid is this process's. Optional server identifies one
// embedded server. nats-ready's optional stage distinguishes admission and constructor cluster
// readiness from launch readiness. A cluster row names members instead of one server.
const (
	outputsVariable = "TEST_UNDECLARED_OUTPUTS_DIR"
	timingFile      = "services-start.jsonl"
)

// observing reports whether the caller requested real startup measurements.
func observing() bool { return os.Getenv(outputsVariable) != "" }

// observeBegin reads no clock and allocates nothing when measurements are disabled.
func observeBegin() time.Time {
	if !observing() {
		return time.Time{}
	}
	return time.Now()
}

// timingMu keeps two lines written at once in this process from interleaving. Another process
// appends its own lines whole: each is one write to a file opened to append.
var timingMu sync.Mutex

// writeTiming appends the line of part, which took took, to the timing file, and fails t, naming
// the file, when it cannot. It writes nothing when Bazel set no outputs directory.
func writeTiming(t testing.TB, part string, took time.Duration, server, stage string, members []string) {
	t.Helper()
	dir := os.Getenv(outputsVariable)
	if dir == "" {
		return
	}
	line, err := json.Marshal(struct {
		Service string   `json:"service"`
		Part    string   `json:"part"`
		Seconds float64  `json:"seconds"`
		PID     int      `json:"pid"`
		Stage   string   `json:"stage,omitempty"`
		Server  string   `json:"server,omitempty"`
		Members []string `json:"members,omitempty"`
	}{"nats", part, took.Seconds(), os.Getpid(), stage, server, members})
	if err != nil {
		t.Errorf("encode the NATS server's %s timing line: %v", part, err)
		return
	}
	path := filepath.Join(dir, timingFile)
	timingMu.Lock()
	defer timingMu.Unlock()
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
	if err != nil {
		t.Errorf("open %s for the NATS server's %s timing line: %v", path, part, err)
		return
	}
	_, err = file.Write(append(line, '\n'))
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		t.Errorf("append the NATS server's %s timing line to %s: %v", part, path, err)
	}
}

// startTimes are the parts of one launch of a server (Server.launch): made, from the launch's
// begin to nats-server's Start, which is the configuration's parse and nats-server's NewServer,
// where the configuration's accounts and users are built; ran, from Start to the end of the
// launch, the server accepting connections and Start having returned; and, for a server with
// JetStream, jetStream, the part of ran between the two lines of its log that bound its
// JetStream's start (logCapture), with jetStreamLogged false when the run logged no such pair.
type startTimes struct {
	made, ran, jetStream           time.Duration
	withJetStream, jetStreamLogged bool
}

// write appends the launch's timing lines (writeTiming): nats-start (made), nats-jetstream
// (jetStream) for a server with JetStream, and nats-ready (ran less jetStream), so the lines of
// one launch add up to the whole launch. startIn writes them for a server's first launch alone, the
// server's start; a Start or Restart a test makes later is the test's own work. A server with
// JetStream whose log holds no such pair fails t when the lines are written: its nats-jetstream
// line would be missing with no reason given.
func (s startTimes) write(t testing.TB, server string) {
	t.Helper()
	if !observing() {
		return
	}
	writeTiming(t, "nats-start", s.made, server, "", nil)
	ready := s.ran
	if s.withJetStream {
		if !s.jetStreamLogged {
			t.Errorf("the NATS server with JetStream logged no %q line followed by %q, which bound its JetStream's start, so its nats-jetstream timing line is not written", jetStreamStarting, clientsListening)
		} else {
			writeTiming(t, "nats-jetstream", s.jetStream, server, "", nil)
			ready -= s.jetStream
		}
	}
	writeTiming(t, "nats-ready", ready, server, "", nil)
}
