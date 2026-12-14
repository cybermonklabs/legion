// Package testservicetiming records the startup of test server processes in a timing file: each
// part is one JSON object {"service": …, "part": …, "seconds": …, "pid": …} on a line of its own,
// appended to services-start.jsonl in the directory where Bazel keeps a test's undeclared outputs
// ($TEST_UNDECLARED_OUTPUTS_DIR, which each CI job's bazel-bep-* artifact keeps), and written
// nowhere when that directory is not set, as under a plain go test. The embedded NATS server
// (internal/testnats) and the Postgres launcher (bazel/postgres/pg_server.sh) write their own parts
// to the same file in the same shape. This package writes process-start, process-ready,
// process-prepare and the Postgres templates' template part.
//
// pid identifies the measured command: the server process, its launcher, or a preparation command
// such as initdb.
package testservicetiming

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

const (
	outputsVariable = "TEST_UNDECLARED_OUTPUTS_DIR"
	timingFile      = "services-start.jsonl"
)

type record struct {
	Service string  `json:"service"`
	Part    string  `json:"part"`
	Seconds float64 `json:"seconds"`
	PID     int     `json:"pid"`
	Server  string  `json:"server,omitempty"`
}

// Option adds optional identity to the timing records of one process start.
type Option func(*record)

// Server identifies the endpoint whose templates share these process timing records.
func Server(key string) Option {
	return func(line *record) { line.Server = key }
}

// Process appends the two parts of one start of a server: process-start, from began, where this
// server's start began (its own initdb, copy or configuration included, where the test makes them
// before the start), to started, where the start of its command returned; and process-ready, from
// started to ready, the first pass of the test's own readiness check. The two spans do not
// overlap, so together they are the server's whole start. Call it once for each start, once its
// readiness check has passed: a start that failed has no ready part, and a restart is a start of
// its own. Both lines go in one write, so the file never holds one without the other, whatever
// else writes it at the same time. It answers why it could not append them.
func Process(service string, pid int, began, started, ready time.Time, opts ...Option) error {
	return appendParts(service, pid, opts,
		span{"process-start", started.Sub(began)},
		span{"process-ready", ready.Sub(started)},
	)
}

// Preparation appends process-prepare, from began to ended: work that a test binary does once,
// outside any one server's start, for the servers it starts afterwards, such as the untouched
// data directory that initdb makes for the broker's storetest and that each server's start then
// copies. No process-start holds it, so it counts once for the binary. It answers why it could not
// append it.
func Preparation(service string, pid int, began, ended time.Time) error {
	return appendParts(service, pid, nil, span{"process-prepare", ended.Sub(began)})
}

// Template appends template, the time took that this process spent finding or making one Postgres
// template database, of the server at server: host:port, with no credential or database name, or
// "" for none. pid is this process's. It answers why it could not append it.
func Template(took time.Duration, server string) error {
	return appendParts("postgres", os.Getpid(), []Option{Server(server)}, span{"template", took})
}

// span is one part of a server's start and the time it took.
type span struct {
	part string
	took time.Duration
}

// appendParts appends one line for each of spans, of service's server whose command is pid, to
// the timing file in one write, and answers why it could not. It writes nothing when Bazel set no
// outputs directory. One write to a file opened to append lands whole after what the file held,
// against every other writer of the file, in this process or another, so no lock is needed to
// keep the lines of one call together.
func appendParts(service string, pid int, opts []Option, spans ...span) error {
	dir := os.Getenv(outputsVariable)
	if dir == "" {
		return nil
	}
	line := record{Service: service, PID: pid}
	for _, option := range opts {
		option(&line)
	}
	var lines bytes.Buffer
	encoder := json.NewEncoder(&lines)
	for _, s := range spans {
		// The keys in the order every writer of the file gives them; Encode ends the line.
		line.Part, line.Seconds = s.part, s.took.Seconds()
		if err := encoder.Encode(line); err != nil {
			return fmt.Errorf("encode the %s server's %s timing line: %w", service, s.part, err)
		}
	}
	path := filepath.Join(dir, timingFile)
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
	if err != nil {
		return fmt.Errorf("open %s for the %s server's timing lines: %w", path, service, err)
	}
	_, err = file.Write(lines.Bytes())
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return fmt.Errorf("append the %s server's timing lines to %s: %w", service, path, err)
	}
	return nil
}
