// Package leanwire is the Go side of the comparison between a package's Go functions and their
// Lean copy (LeanWire.lean in this directory is the Lean side), for the envoy module's copies and
// the daemon module's, which imports this module: one wire for every copy. A comparison test
// holds each call as a Probe: the call of the line protocol, its function in "fn" and its
// arguments as encoding/json writes them, and the Go function's own answer in the shape the
// protocol writes the copy's. Copy.Compare sends a test's probes to the copy in one line and fails
// the test at the first answer that differs; a test that compares more than answers sends its own
// line through Copy.Serve.
//
// A Copy answers in one of two ways: linked into the test binary by cgo, in the leanlink build
// of a package whose Lean project lays out the link (the daemon's classify/lean), or as the
// program its environment variable names, over a pipe, in the default build. Only test files
// import this package, and it imports no cgo itself, so it links no Lean into anything.
package leanwire

import (
	"bufio"
	"bytes"
	"encoding/json"
	"math/rand/v2"
	"os"
	"os/exec"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"
)

// Probe is one call of the line protocol and the Go function's own answer to it.
type Probe struct {
	// Call is the function's name under "fn" and its arguments under the names the copy's
	// dispatch reads.
	Call map[string]any
	// Answer is the Go function's result in the shape the protocol writes the copy's: the
	// copy's answer must decode to the same value.
	Answer any
}

// Copy is one Lean copy a comparison test talks to.
type Copy struct {
	env    string
	linked func(line []byte) []byte

	once sync.Once
	err  error
	mu   sync.Mutex
	in   *bufio.Writer
	out  *bufio.Reader
}

// NewCopy is the copy whose program env names, the environment variable a pipeline points at
// the program `lake build` writes.
func NewCopy(env string) *Copy { return &Copy{env: env} }

// Link makes c answer with the copy linked into this binary, which the leanlink build of the
// test package calls from an init function. Every comparison then runs in this process, and env
// is no longer read.
func (c *Copy) Link(serve func(line []byte) []byte) { c.linked = serve }

// Linked reports whether c answers with a copy linked into this binary.
func (c *Copy) Linked() bool { return c.linked != nil }

// Path is the program c's environment variable names, and "" where it is unset or names no
// file, so a default build of the module needs no Lean toolchain and no built program, and a run
// that does compare says which program it compared against rather than whatever a past lake
// build left in the tree.
func (c *Copy) Path() string {
	bin := os.Getenv(c.env)
	if bin == "" {
		return ""
	}
	if fi, err := os.Stat(bin); err != nil || fi.IsDir() {
		return ""
	}
	return bin
}

// Available reports whether c has a copy to answer with: the linked one, or the program.
func (c *Copy) Available() bool { return c.linked != nil || c.Path() != "" }

// Serve answers one line with the copy. The program is started once and kept alive, since a
// process per line costs milliseconds and would dominate the run; Go runs each fuzz worker as a
// process of its own, so that is one program per worker, and the mutex keeps the protocol one
// conversation when -parallel drives one worker from several goroutines.
func (c *Copy) Serve(t testing.TB, line []byte) []byte {
	t.Helper()
	if c.linked != nil {
		return c.linked(line)
	}
	c.once.Do(func() {
		cmd := exec.Command(c.Path())
		cmd.Stderr = os.Stderr
		stdin, err := cmd.StdinPipe()
		if err != nil {
			c.err = err
			return
		}
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			c.err = err
			return
		}
		if c.err = cmd.Start(); c.err != nil {
			return
		}
		c.in, c.out = bufio.NewWriter(stdin), bufio.NewReaderSize(stdout, 1<<20)
	})
	if c.err != nil {
		t.Fatalf("start the Lean copy %s: %v", c.Path(), c.err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.in.Write(line)
	c.in.WriteByte('\n')
	if err := c.in.Flush(); err != nil {
		t.Fatalf("write to the Lean copy: %v", err)
	}
	resp, err := c.out.ReadBytes('\n')
	if err != nil {
		t.Fatalf("read from the Lean copy: %v", err)
	}
	return resp
}

// Line is the protocol's line for probes: {"calls":[...]}.
func Line(probes []Probe) ([]byte, error) {
	calls := make([]map[string]any, len(probes))
	for i, p := range probes {
		calls[i] = p.Call
	}
	return json.Marshal(map[string]any{"calls": calls})
}

// Compare sends every probe to the copy in one line and fails t at the first answer that differs
// from the Go function's. Answers are compared as values, every number as its digits, not as
// bytes: the copy writes an object's keys in its own order and encoding/json writes a struct's
// fields in declaration order.
func (c *Copy) Compare(t testing.TB, probes []Probe) {
	t.Helper()
	line, err := Line(probes)
	if err != nil {
		t.Fatal(err)
	}
	var lean struct {
		Answers []json.RawMessage `json:"answers"`
		Error   string            `json:"error"`
	}
	resp := c.Serve(t, line)
	if err := json.Unmarshal(resp, &lean); err != nil {
		t.Fatalf("the copy's answer %q: %v", resp, err)
	}
	if lean.Error != "" {
		t.Fatalf("the copy could not read the line %s: %s", line, lean.Error)
	}
	if len(lean.Answers) != len(probes) {
		t.Fatalf("the copy answered %d calls of %d", len(lean.Answers), len(probes))
	}
	for i, p := range probes {
		goJSON, err := json.Marshal(p.Answer)
		if err != nil {
			t.Fatal(err)
		}
		if want, got := decode(t, lean.Answers[i]), decode(t, goJSON); !reflect.DeepEqual(want, got) {
			callJSON, _ := json.Marshal(p.Call)
			t.Fatalf("Go and the Lean copy disagree on %v\ncall: %s\nlean: %s\ngo:   %s", p.Call["fn"], callJSON, lean.Answers[i], goJSON)
		}
	}
}

func decode(t testing.TB, raw []byte) any {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		t.Fatalf("answer %s: %v", raw, err)
	}
	return v
}

// ValidUTF8 reports whether encoding/json writes v as valid UTF-8 with no U+FFFD standing in for
// a byte that was not. A copy's strings are Lean Strings, which hold valid UTF-8 alone, so a case
// it does not hold is out of the comparison's scope: Go would send U+FFFD and the two sides would
// be compared on different strings.
func ValidUTF8(v any) bool {
	b, _ := json.Marshal(v)
	return utf8.Valid(b) && !bytes.Contains(b, []byte(`\ufffd`))
}

// FixedSeeds is the seeds and the count of byte strings a comparison's fixed-seed test draws:
// LEGION_MODEL_SEEDS (decimal seeds, comma-separated) and LEGION_MODEL_CASES where the pipeline
// passes its manifest's, and seeds and cases otherwise. A value it cannot read fails t rather
// than running the defaults nobody asked for.
func FixedSeeds(t testing.TB, seeds []uint64, cases int) ([]uint64, int) {
	t.Helper()
	if v := os.Getenv("LEGION_MODEL_SEEDS"); v != "" {
		seeds = nil
		for _, part := range strings.Split(v, ",") {
			seed, err := strconv.ParseUint(strings.TrimSpace(part), 10, 64)
			if err != nil {
				t.Fatalf("LEGION_MODEL_SEEDS=%q: %v", v, err)
			}
			seeds = append(seeds, seed)
		}
	}
	if v := os.Getenv("LEGION_MODEL_CASES"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			t.Fatalf("LEGION_MODEL_CASES=%q is no positive count", v)
		}
		cases = n
	}
	return seeds, cases
}

// FixedInputs is the n byte strings seed draws, each up to 160 bytes long, every byte drawn by a
// PCG seeded with seed, so every machine and every run draws the same ones.
func FixedInputs(seed uint64, n int) [][]byte {
	rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
	inputs := make([][]byte, n)
	for i := range inputs {
		b := make([]byte, rng.IntN(161))
		for j := range b {
			b[j] = byte(rng.Uint32())
		}
		inputs[i] = b
	}
	return inputs
}
