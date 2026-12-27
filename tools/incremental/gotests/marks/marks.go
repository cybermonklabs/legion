// Package marks reads what a recorded Go test binary wrote of the declarations that each of its tests
// executed (tools/reusego/rechook), one file for each process.
package marks

import (
	"bufio"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Process is what one process of the test binary ran.
//
// Tests are in the order in which they ended, a subtest before the test that holds it. Shared names
// the declarations that ran while no test held a record: start-up, and work that nothing ties to a
// test. Why says why the file does not show everything that ran, and is empty where it does.
type Process struct {
	Tests      []Test
	Shared     []string
	SharedSeen []Seen
	// Starts are the declarations whose own code starts a program.
	Starts map[string]bool
	Why    string
}

// Seen is something outside the process that code looked at: "open" or "stat" with a path, or "getenv"
// with the name of a variable.
type Seen [2]string

// Test is one test or subtest. Name is as go test reports it, and Decls are the declarations that ran
// while it held the record, those of its subtests among them.
type Test struct {
	Name   string
	Result string
	Decls  []string
	Seen   []Seen
}

type line struct {
	Kind    string   `json:"kind"`
	Base    uint64   `json:"base"`
	Path    string   `json:"path"`
	Skipped int      `json:"skipped"`
	Decls   []string `json:"decls"`
	Parts   []string `json:"parts"`
	Result  string   `json:"result"`
	IDs     string   `json:"ids"`
	Seen    []Seen   `json:"seen"`
	Unseen  []string `json:"unseen"`
}

// ReadDir reads every process of a run. A run that wrote no file is an error, because nothing can tell
// it from a run that recorded nothing.
func ReadDir(dir string) ([]Process, error) {
	paths, err := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	if err != nil {
		return nil, err
	}
	if len(paths) == 0 {
		return nil, fmt.Errorf("%s holds no file of marks", dir)
	}
	slices.Sort(paths)
	out := make([]Process, 0, len(paths))
	for _, path := range paths {
		p, err := Read(path)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

// Read reads the file of one process.
func Read(path string) (Process, error) {
	file, err := os.Open(path)
	if err != nil {
		return Process{}, err
	}
	defer file.Close()
	p := Process{Starts: map[string]bool{}}
	var tests []line
	var shared []uint64
	names := map[uint64]string{}
	for in := bufio.NewReader(file); ; {
		data, err := in.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			if len(data) > 0 {
				p.fault("the file ends in the middle of a line")
			}
			break
		}
		if err != nil {
			return Process{}, err
		}
		var l line
		if err := json.Unmarshal(data, &l); err != nil {
			return Process{}, fmt.Errorf("%s: %w", path, err)
		}
		switch l.Kind {
		case "pkg":
			if l.Skipped > 0 {
				p.fault("%d declarations of %s run without a mark", l.Skipped, l.Path)
			}
			for i, name := range l.Decls {
				names[l.Base+uint64(i)] = name
				if i < len(l.Unseen) && slices.Contains(strings.Split(l.Unseen[i], ","), "program") {
					p.Starts[name] = true
				}
			}
		case "unattributed":
			ids, err := decode(l.IDs)
			if err != nil {
				return Process{}, fmt.Errorf("%s: %w", path, err)
			}
			shared = append(shared, ids...)
			p.SharedSeen = append(p.SharedSeen, l.Seen...)
		case "test":
			tests = append(tests, l)
		default:
			return Process{}, fmt.Errorf("%s: a line of the unknown kind %q", path, l.Kind)
		}
	}
	p.Shared = p.named(names, shared)
	for _, l := range tests {
		ids, err := decode(l.IDs)
		if err != nil {
			return Process{}, fmt.Errorf("%s: %w", path, err)
		}
		p.Tests = append(p.Tests, Test{Name: strings.Join(l.Parts, "/"), Result: l.Result, Decls: p.named(names, ids), Seen: l.Seen})
	}
	return p, nil
}

func (p *Process) fault(format string, args ...any) {
	if p.Why == "" {
		p.Why = fmt.Sprintf(format, args...)
	}
}

func (p *Process) named(names map[uint64]string, ids []uint64) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		name, ok := names[id]
		if !ok {
			p.fault("mark %d names no declaration", id)
			continue
		}
		out = append(out, name)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func decode(encoded string) ([]uint64, error) {
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, err
	}
	var ids []uint64
	last := uint64(0)
	for len(raw) > 0 {
		delta, size := binary.Uvarint(raw)
		if size <= 0 {
			return nil, fmt.Errorf("mark %d is no whole number", len(ids)+1)
		}
		last += delta
		ids = append(ids, last)
		raw = raw[size:]
	}
	return ids, nil
}
