// Package marks reads what a recorded Go test binary wrote of the declarations that each of its tests
// executed (tools/incremental/gotests/reusego/rechook), one file for each process.
package marks

import (
	"bufio"
	"bytes"
	"cmp"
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
// test. Parallel is how many tests that call t.Parallel it runs beside each other, and 0 where no test began.
// Why says why the file does not show everything that ran, and is empty where it does.
type Process struct {
	Tests      []Test
	Shared     []string
	SharedSeen []Seen
	Parallel   int
	Why        string
}

// Seen is something that code asked the Go runtime, by its kind and what was asked of it (../asked.go).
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
	Kind   string   `json:"kind"`
	Base   uint64   `json:"base"`
	Path   string   `json:"path"`
	Decls  []string `json:"decls"`
	Parts  []string `json:"parts"`
	Result string   `json:"result"`
	IDs    string   `json:"ids"`
	Seen   []Seen   `json:"seen"`

	Parallel int `json:"parallel"`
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

// Parallel gives Process.Parallel by the file of a process that can still run, and 0 where the file does not say it yet.
func Parallel(path string) int {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	for text := range bytes.Lines(data) {
		var l line
		if bytes.HasPrefix(text, []byte(`{"kind":"limit"`)) && json.Unmarshal(text, &l) == nil {
			return l.Parallel
		}
	}
	return 0
}

// Read reads the file of one process.
func Read(path string) (Process, error) {
	file, err := os.Open(path)
	if err != nil {
		return Process{}, err
	}
	defer file.Close()
	var p Process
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
			for i, name := range l.Decls {
				names[l.Base+uint64(i)] = name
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
		case "limit":
			p.Parallel = cmp.Or(p.Parallel, l.Parallel)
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
		one := Test{Name: strings.Join(l.Parts, "/"), Result: l.Result, Decls: p.named(names, ids), Seen: l.Seen}
		at := slices.IndexFunc(p.Tests, func(t Test) bool { return t.Name == one.Name })
		if at < 0 {
			p.Tests = append(p.Tests, one)
			continue
		}
		// A package and its external test package can each have a test of this name, and a TestMain can run
		// the tests twice.
		was := &p.Tests[at]
		was.Decls, was.Seen = union(was.Decls, one.Decls), append(was.Seen, one.Seen...)
		if one.Result == "fail" {
			was.Result = one.Result
		}
	}
	return p, nil
}

func union(a, b []string) []string {
	both := slices.Concat(a, b)
	slices.Sort(both)
	return slices.Compact(both)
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
