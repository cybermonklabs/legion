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

const (
	outputsVariable = "TEST_UNDECLARED_OUTPUTS_DIR"
	timingFile      = "services-start.jsonl"
)

func observing() bool { return os.Getenv(outputsVariable) != "" }

func observeBegin() time.Time {
	if !observing() {
		return time.Time{}
	}
	return time.Now()
}

var timingMu sync.Mutex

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

type startTimes struct {
	made, ran, jetStream           time.Duration
	withJetStream, jetStreamLogged bool
}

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
