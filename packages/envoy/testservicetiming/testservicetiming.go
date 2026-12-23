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

type Option func(*record)

func Server(key string) Option {
	return func(line *record) { line.Server = key }
}

func Process(service string, pid int, began, started, ready time.Time, opts ...Option) error {
	return appendParts(service, pid, opts,
		span{"process-start", started.Sub(began)},
		span{"process-ready", ready.Sub(started)},
	)
}

func Preparation(service string, pid int, began, ended time.Time) error {
	return appendParts(service, pid, nil, span{"process-prepare", ended.Sub(began)})
}

func Template(took time.Duration, server string) error {
	return appendParts("postgres", os.Getpid(), []Option{Server(server)}, span{"template", took})
}

type span struct {
	part string
	took time.Duration
}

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
