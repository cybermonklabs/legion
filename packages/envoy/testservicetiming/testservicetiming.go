// Package testservicetiming appends the start of a server that a test runs as a process of its
// own (a PostgreSQL, NATS, PgBouncer or SeaweedFS the test starts itself, not one that svcinit or
// rules_itest starts for it, nor a server embedded in the test process) to the timing file of the
// services pilot: each part is one JSON object {"service": …, "part": …, "seconds": …, "pid": …} on a
// line of its own, appended to services-start.jsonl in the directory where Bazel keeps a test's
// undeclared outputs ($TEST_UNDECLARED_OUTPUTS_DIR, which each CI job's bazel-bep-* artifact
// keeps), and written nowhere when that directory is not set, as under a plain go test. The
// embedded NATS server (internal/testnats), the Postgres templates (storetest) and the Postgres
// launcher (bazel/postgres/pg_server.sh) write their own parts to the same file in the same shape;
// the parts of this package are process-start, process-ready and process-prepare, which the
// reader keeps apart from theirs.
//
// pid is the managed startup command's: the server's own where the test starts the server, and a
// launcher's where the test starts a launcher that starts the server, so the parts name the
// command the test ran rather than a server pid the test never saw.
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
// overlap, so the reader adds both to the target's start. Call it once for each start, once its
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
// copies. No process-start holds it, so the reader adds it once. It answers why it could not
// append it.
func Preparation(service string, pid int, began, ended time.Time) error {
	return appendParts(service, pid, nil, span{"process-prepare", ended.Sub(began)})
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
