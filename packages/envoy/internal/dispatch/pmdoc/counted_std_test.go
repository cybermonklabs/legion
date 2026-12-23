package pmdoc

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/genbytealg"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Runtime search and builtin counters belong to the goroutine that runs the operation.
// Standard-library coverage is process-wide growth during the operation window, not a
// goroutine-local count. Keeping those statements separate from pmdoc and its modules
// leaves the recorded ceilings unchanged.
//
// Allocation bounds the runtime's own copies and zeroing, including the exact fresh nil
// append in bytes.growSlice. Its copy of old contents and explicit clears remain counted.
// Fixed-size work written inline by the compiler is bounded by counted statements.

// countedStdPackages are the standard-library packages whose statements the counted build counts:
// each that pmdoc or a package it builds with reaches (countedStdReached) with a Go loop over data
// its caller passes, a text, a slice, a map or a value. pmdoc_counted_binary's std_coverpkg names
// them again for Bazel's build, and countedStdLive refuses a binary whose coverage holds a
// different list.
var countedStdPackages = []string{
	"bytes",
	"encoding/base32",
	"encoding/base64",
	"encoding/binary",
	"encoding/hex",
	"encoding/json",
	"encoding/json/internal/jsonwire",
	"encoding/json/jsontext",
	"encoding/json/v2",
	"errors",
	"fmt",
	"hash/maphash",
	"html",
	"internal/fmtsort",
	"internal/strconv",
	"internal/stringslite",
	"internal/sync",
	"io",
	"log/slog",
	"maps",
	"math/rand/v2",
	"net/netip",
	"net/url",
	"reflect",
	"regexp",
	"regexp/syntax",
	"slices",
	"sort",
	"strconv",
	"strings",
	"sync",
	"time",
	"unicode/utf16",
	"unicode/utf8",
}

// uncountedStd are the standard-library packages pmdoc or a package it builds with reaches that
// the counted build does not count, each with why: no call of it loops over its caller's data in
// Go, the build makes no call that does, or the loop is assembly or the runtime's, which the
// overlay counts instead.
var uncountedStd = map[string]string{
	"bufio":                            "goldmark's HTML renderer, difflib and pgx's pgpass and service-file readers write or scan through it; pmdoc parses with goldmark and writes markdown itself, and calls none of them",
	"cmp":                              "compares two values with no loop; two strings it compares with runtime.cmpstring, which genbytealg's overlay counts",
	"container/list":                   "links, unlinks or moves one element a call; bytelru's and bidi's walks over a list are their own loops",
	"context":                          "log/slog passes a context to its handler and reads nothing of it",
	"crypto/hmac":                      "pgx's SCRAM authentication signs with it when it connects to PostgreSQL, which no pmdoc call does",
	"crypto/md5":                       "pgx hashes an MD5 password with it when it connects, and uuid a version 3 id (NewMD5); pmdoc does neither, as it mints version 4 ids",
	"crypto/pbkdf2":                    "pgx's SCRAM authentication derives its key with it when it connects to PostgreSQL, which no pmdoc call does",
	"crypto/rand":                      "writes random bytes into its caller's buffer and reads none of its caller's data; pmdoc fills a fixed array (blockIDBytes)",
	"crypto/sha1":                      "uuid makes a version 5 id with it (NewSHA1), which pmdoc never asks for: it mints version 4 ids",
	"crypto/sha256":                    "its walk over its caller's bytes is crypto/internal/fips140/sha256's block, which genbytealg's overlay builds in its Go form and counts the bytes of (Std)",
	"crypto/sha512":                    "pgx hashes a server's certificate with it for SCRAM channel binding when it connects to PostgreSQL, which no pmdoc call does",
	"crypto/tls":                       "pgx opens a TLS connection to PostgreSQL with it, which no pmdoc call does",
	"crypto/x509":                      "pgx reads and verifies certificates with it when it connects to PostgreSQL, which no pmdoc call does",
	"database/sql":                     "pgx wraps its ErrNoRows once at init, and pgtype checks a query's scan target for its Scanner, which no pmdoc call makes",
	"database/sql/driver":              "uuid and pgtype implement its Valuer and Scanner for a query's values, which no pmdoc call makes",
	"embed":                            "reads files fixed at build time",
	"encoding":                         "declares interfaces, no code",
	"encoding/json/internal":           "declares errors and a marker type, no loop",
	"encoding/json/internal/jsonflags": "sets and reads bits of a fixed set of options, no loop",
	"encoding/json/internal/jsonopts":  "copies a fixed set of options, no loop",
	"encoding/pem":                     "pgx decodes certificate and key files with it when it connects to PostgreSQL, which no pmdoc call does",
	"encoding/xml":                     "pgtype's xml codec encodes and decodes a query's xml values with it, which no pmdoc call makes",
	"hash":                             "declares interfaces, no code",
	"internal/abi":                     "reads the compiler's records of types and functions, which no caller's data sizes",
	"internal/bytealg":                 "its searches and comparisons are assembly, which coverage cannot count: genbytealg's overlay counts the bytes its searches and Compare/runtime.cmpstring read (Std), and runtime.memequal, Equal's comparison, counts the bytes it inspects",
	"internal/byteorder":               "reads or writes one integer of fixed width a call",
	"internal/chacha8rand":             "makes the next block of random numbers, of fixed size, from no caller's data",
	"internal/godebug":                 "net/url's host and query parsing read two settings, whose values come from $GODEBUG once a process, never from their caller's data, and add one to a counter",
	"internal/goarch":                  "declares constants, no code",
	"internal/goexperiment":            "declares constants, no code",
	"internal/race":                    "does nothing without -race, which the counted build turns off",
	"internal/reflectlite":             "reads one value's type or length, or swaps two elements, a call",
	"internal/runtime/atomic":          "runs one atomic operation a call",
	"internal/runtime/maps":            "the runtime's map, which coverage cannot instrument: genbytealg's overlay counts each group, slot and call a map operation visits and the key bytes each hash reads",
	"internal/runtime/sys":             "computes on one machine word a call",
	"internal/synctest":                "reads whether a goroutine runs in a synctest bubble, no loop",
	"internal/unsafeheader":            "declares types, no code",
	"iter":                             "Pull switches to and from a coroutine, with no loop of its own",
	"log":                              "log/slog's default handler writes each record through it: a header of fixed width, a copy of the record and a write",
	"log/internal":                     "holds the function log/slog's default handler writes through, no loop",
	"log/slog/internal":                "declares a flag, no loop",
	"log/slog/internal/buffer":         "appends to a pooled buffer, copies with no loop",
	"math":                             "computes on one or two floats a call",
	"math/bits":                        "computes on one or two words a call",
	"math/big":                         "pgtype makes constants of one word with it at init, and reads numeric values of a query, which no pmdoc call makes",
	"net":                              "pgx dials PostgreSQL, uuid lists interfaces for a version 1 id, and weborigin splits a host and port with it; no pmdoc call does any of these",
	"net/http":                         "httpoutage and listenerwire read three of its status constants, which compile to numbers: no call of it runs",
	"net/http/cookiejar":               "publicsuffix declares its List with its interface type, no call",
	"os":                               "fmt's Print, Printf and Println write to os.Stdout through it: a system call a write",
	"os/user":                          "pgx reads the current user's name with it, once a process, when it parses a connection's settings, which no pmdoc call does",
	"path":                             "net/url joins a path with it in ResolveReference and JoinPath, which no package of the build calls",
	"path/filepath":                    "pgx joins file names with it when it parses a connection's settings, which no pmdoc call does",
	"runtime":                          "coverage cannot instrument the runtime: genbytealg's overlay counts the bytes copy, append, == and clear move, inspect and zero, and leaves out its own allocation, growth and profiling work, which bytes allocated bound",
	"runtime/debug":                    "pmdoc calls Stack, a trace of its own goroutine, which no caller's data sizes",
	"sync/atomic":                      "runs one atomic operation a call",
	"syscall":                          "time reads its zone files through it: system calls, once a zone",
	"unicode":                          "judges one rune a call, against tables of fixed size",
	"unique":                           "net/netip interns an IPv6 zone with Make: one lookup in a trie of fixed depth whose hash reads the zone once, after net/url's counted unescape read each byte of it",
	"unsafe":                           "declares the compiler's operations, no code",
}

// countedStdImported and countedStdImports are the standard-library packages that pmdoc and each
// package it builds with import, and those each standard-library package of its build imports, as
// go list read them where the counted binary was built: genbytealg's overlay adds the file that
// sets them to this package's tests there. In any other build they are empty.
var (
	countedStdImported []string
	countedStdImports  map[string][]string
)

// countedStdReached is the standard-library packages a call of pmdoc can reach with no package left
// out in between: those pmdoc and its other packages import, and those each package of
// countedStdPackages imports, in turn. A package left out ends the walk, as its reason in
// uncountedStd covers the calls it makes.
func countedStdReached(imported []string, imports map[string][]string) []string {
	reached := map[string]bool{}
	next := slices.Clone(imported)
	for len(next) != 0 {
		pkg := next[len(next)-1]
		next = next[:len(next)-1]
		if reached[pkg] {
			continue
		}
		reached[pkg] = true
		if slices.Contains(countedStdPackages, pkg) {
			next = append(next, imports[pkg]...)
		}
	}
	return slices.Sorted(maps.Keys(reached))
}

// countedStdDecided refuses a counted build in which pmdoc reaches a standard-library package that
// neither countedStdPackages nor uncountedStd names, or no longer reaches one they name.
func countedStdDecided(imported []string, imports map[string][]string) error {
	if len(imported) == 0 {
		return errors.New("the counted build lists none of the standard-library packages pmdoc imports: its overlay is not genbytealg's")
	}
	var both []string
	for _, pkg := range countedStdPackages {
		if _, ok := uncountedStd[pkg]; ok {
			both = append(both, pkg)
		}
	}
	if len(both) != 0 {
		return fmt.Errorf("countedStdPackages counts %s, which uncountedStd leaves out", strings.Join(both, ", "))
	}
	reached := countedStdReached(imported, imports)
	decided := append(slices.Collect(maps.Keys(uncountedStd)), countedStdPackages...)
	slices.Sort(decided)
	var undecided, unreached []string
	for _, pkg := range reached {
		if !slices.Contains(decided, pkg) {
			undecided = append(undecided, pkg)
		}
	}
	for _, pkg := range decided {
		if !slices.Contains(reached, pkg) {
			unreached = append(unreached, pkg)
		}
	}
	if len(undecided) != 0 {
		return fmt.Errorf("pmdoc reaches the standard-library packages %s, which countedStdPackages does not count and uncountedStd gives no reason to leave out",
			strings.Join(undecided, ", "))
	}
	if len(unreached) != 0 {
		return fmt.Errorf("countedStdPackages and uncountedStd name %s, which pmdoc no longer reaches", strings.Join(unreached, ", "))
	}
	return nil
}

// countedBuiltinStart, countedBuiltinRead and countedBuiltinStop start, read and stop the count of
// the calling goroutine's standard-library and builtin work: Std, bytes moved, compared and
// cleared, map steps, map hashed bytes and goroutines started, in that order. genbytealg's reader
// file sets them in the counted build; in any other build they count nothing.
var (
	countedBuiltinStart      = func() {}
	countedBuiltinRead       = func() [7]uint64 { return [7]uint64{} }
	countedBuiltinStop       = func() [7]uint64 { return [7]uint64{} }
	countedStatementsPrepare = func([]string) error { return nil }
	countedStatementsRead    = func() [2]uint64 { return [2]uint64{} }
)

// countedToolchain is the go command that builds the counted binary, and the overlay it builds
// with.
type countedToolchain struct {
	binary, overlay string
	env             []string
}

// Coverage tools open SDK sources directly, so the counted build must use the private GOROOT
// that genbytealg materializes rather than the original SDK plus an in-memory overlay.
func countedStdToolchain(t *testing.T, dir string) (countedToolchain, error) {
	t.Helper()
	env, err := countedCommand(t, "read the go command's GOROOT", nil, "go", "env", "GOROOT", "GOVERSION")
	if err != nil {
		return countedToolchain{}, err
	}
	lines := strings.Split(strings.TrimSuffix(string(env), "\n"), "\n")
	if len(lines) != 2 {
		return countedToolchain{}, fmt.Errorf("go env GOROOT GOVERSION printed %q, want two lines", env)
	}
	goroot, version := lines[0], lines[1]
	pmdoc, err := os.Getwd()
	if err != nil {
		return countedToolchain{}, err
	}
	generated := filepath.Join(dir, "bytealg")
	if err := os.Mkdir(generated, 0o755); err != nil {
		return countedToolchain{}, err
	}
	overlay := filepath.Join(generated, "overlay.json")
	if err := genbytealg.Write(testwait.Context(t), goroot, pmdoc, overlay); err != nil {
		return countedToolchain{}, fmt.Errorf("generate the counted build's overlay from %s's: %w", version, err)
	}
	root := filepath.Join(generated, "goroot")
	return countedToolchain{binary: filepath.Join(root, "bin", "go"), overlay: overlay, env: []string{"GOROOT=" + root, "GOTOOLCHAIN=local"}}, nil
}

// stdCheckMode is the counted child that runs each kind of work the counted build counts once, in
// a count of its own, and a strings.LastIndexAny over stdCheckBytes bytes, and reports each count
// and the standard-library packages the build lists.
const (
	stdCheckMode  = "std-check"
	stdCheckBytes = 1001
)

// stdCheckCounts is each count stdCheck takes, by the work it does, in the order of
// countedBuiltinRead. Each is the bytes that work reads, moves, inspects or zeroes, worked out by
// hand: an ordering comparison or IndexByte reads through the last byte; SHA-256 reads each
// 64-byte block of the text and its padding; an equality that differs at the first byte reads one
// 8-byte word; and a lookup that misses a map of strings hashes its key once. The lookup's map
// steps depend on where the key's hash lands, so the check holds them to at least one. SHA-256's
// rows hold no bytes moved (stdCheckMovedFree), since its digest's 32-byte append is a copy of a
// size fixed at compile time, which amd64 sends to memmove and arm64 writes inline, and the copy and
// append rows already hold bytes moved exactly.
var stdCheckCounts = map[string][7]uint64{
	"strings.IndexByte":           {stdCheckBytes},
	"strings.Compare":             {stdCheckBytes},
	"bytes.Compare":               {stdCheckBytes},
	"<":                           {stdCheckBytes},
	"sha256.Sum256 of abc":        {64},
	"sha256.Sum256 of 1024 bytes": {1088},
	"sha256.Sum256 of 4096 bytes": {4160},
	"copy":                        {0, stdCheckBytes},
	"append within capacity":      {0, stdCheckBytes},
	"==":                          {0, 0, stdCheckBytes},
	"== of texts that differ at their first byte": {0, 0, 8},
	"bytes.Equal":                {0, 0, stdCheckBytes},
	"clear":                      {0, 0, 0, stdCheckBytes},
	"bytes.Buffer growth":        {0, 64},
	"clear after growth":         {0, 64, 0, 64},
	"clear of reused capacity":   {0, 0, 0, stdCheckBytes},
	"a lookup that misses a map": {0, 0, 0, 0, 1, stdCheckBytes},
	"clear of an empty map":      {},
}

// stdCheckMovedFree are the rows of stdCheckCounts whose bytes moved countedStdLive does not hold.
var stdCheckMovedFree = []string{"sha256.Sum256 of abc", "sha256.Sum256 of 1024 bytes", "sha256.Sum256 of 4096 bytes"}

// countedStdLive refuses a counted build whose standard-library or builtin counts are dead, credit
// another goroutine's work, or read other than stdCheckCounts, or whose counted packages are not
// those pmdoc reaches (countedStdDecided): checkGrowth takes two zero readings for no work, so
// every counted leaf would then pass work the standard library or a builtin repeats. A second
// goroutine repeats each kind of work during the counts, so a count that took its work would read
// more. A strings.LastIndexAny that finds nothing runs a statement of strings for each byte. A
// profile names every block of each package the build counts, run or not, so it also refuses a
// binary that leaves out a package of countedStdPackages, as parseCountedProfile refuses one that
// counts a standard-library package beyond them.
func countedStdLive(t *testing.T, binary string) error {
	t.Helper()
	what := "the counted build's standard-library check"
	profile := filepath.Join(t.TempDir(), "profile.txt")
	measured, err := runCountedChild(t, binary, what, profile, countedModeEnv+"="+stdCheckMode)
	if err != nil {
		return err
	}
	if err := countedStdDecided(measured.StdImported, measured.StdImports); err != nil {
		return err
	}
	counted, err := readCountedProfile(profile, what)
	if err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(stdCheckCounts)) {
		want, got := stdCheckCounts[name], measured.Checks[name]
		if name == "a lookup that misses a map" && got[4] >= want[4] {
			want[4] = got[4]
		}
		if slices.Contains(stdCheckMovedFree, name) {
			want[1] = got[1]
		}
		if got != want {
			return fmt.Errorf("the counted build counted %v for %s, want %v (Std, moved, compared, cleared, map steps, map hashed, goroutines): its overlay is not genbytealg's, or it credits work it should not",
				got, name, want)
		}
	}
	if measured.Stages.StdStatements < stdCheckBytes {
		return fmt.Errorf("the counted build counted %d statements of the standard library in a window whose strings.LastIndexAny read %d bytes: coverage does not count them",
			measured.Stages.StdStatements, stdCheckBytes)
	}
	if want := stdCheckBuffers(); !slices.Equal(measured.Buffers, want) {
		return fmt.Errorf("bytes.Buffer answered %v in the counted build, want the invoking build's %v", measured.Buffers, want)
	}
	held := make(map[string]bool)
	for _, block := range counted.blocks {
		if block.std {
			held[block.pkg] = true
		}
	}
	for _, pkg := range countedStdPackages {
		if !held[pkg] {
			return fmt.Errorf("the counted build's coverage holds no block of %s: its -coverpkg leaves it out", pkg)
		}
	}
	return nil
}

func countedStatementGrowth(t *testing.T, before, after [2]uint64) uint64 {
	t.Helper()
	if before[1] != 0 || after[1] != 0 {
		t.Fatalf("standard-library statement reader failed with status %d before and %d after the operation", before[1], after[1])
	}
	if after[0] < before[0] {
		t.Fatalf("standard-library statements fell from %d to %d inside one operation window", before[0], after[0])
	}
	return after[0] - before[0]
}

//go:noinline
func stdCheckEqual(a, b string) bool { return a == b }

//go:noinline
func stdCheckLess(a, b string) bool { return a < b }

// stdCheckWork is one goroutine's inputs for stdCheck, so two goroutines can do the same work
// without sharing what it writes.
type stdCheckWork struct {
	text, other, differs, lookup string
	textBytes, otherBytes, same  []byte
	buffer                       []byte
	growth, reused               []byte
	grown                        *bytes.Buffer
	sha                          map[string][]byte
	table, empty                 map[string]int
	answer                       string
}

func newStdCheckWork() *stdCheckWork {
	w := &stdCheckWork{
		text:   strings.Repeat("a", stdCheckBytes-1) + ";",
		other:  strings.Repeat("a", stdCheckBytes-1) + "#",
		lookup: strings.Repeat("k", stdCheckBytes),
		buffer: make([]byte, 0, stdCheckBytes),
		growth: bytes.Repeat([]byte("x"), 64),
		reused: bytes.Repeat([]byte("x"), stdCheckBytes),
		sha:    map[string][]byte{"abc": []byte("abc"), "1024 bytes": bytes.Repeat([]byte("a"), 1024), "4096 bytes": bytes.Repeat([]byte("a"), 4096)},
		table:  map[string]int{},
		empty:  map[string]int{},
	}
	w.differs = "b" + w.text[1:]
	w.textBytes, w.otherBytes, w.same = []byte(w.text), []byte(w.other), []byte(w.text)
	for i := range 64 {
		w.table[strconv.Itoa(i)] = i
	}
	return w
}

// steps are the work of each count, by name, and what each answers, read after the count.
func (w *stdCheckWork) steps() map[string]struct {
	do     func()
	answer func() string
} {
	type step = struct {
		do     func()
		answer func() string
	}
	var index, order, copied int
	var less, equal, held bool
	steps := map[string]step{
		"strings.IndexByte":      {func() { index = strings.IndexByte(w.text, ';') }, func() string { return strconv.Itoa(index) }},
		"strings.Compare":        {func() { order = strings.Compare(w.text, w.other) }, func() string { return strconv.Itoa(order) }},
		"bytes.Compare":          {func() { order = bytes.Compare(w.textBytes, w.otherBytes) }, func() string { return strconv.Itoa(order) }},
		"<":                      {func() { less = stdCheckLess(w.text, w.other) }, func() string { return strconv.FormatBool(less) }},
		"copy":                   {func() { copied = copy(w.buffer[:stdCheckBytes], w.textBytes) }, func() string { return strconv.Itoa(copied) }},
		"append within capacity": {func() { w.buffer = append(w.buffer[:0], w.textBytes...) }, func() string { return strconv.FormatBool(string(w.buffer) == w.text) }},
		"==":                     {func() { equal = stdCheckEqual(w.text, string(w.same)) }, func() string { return strconv.FormatBool(equal) }},
		"== of texts that differ at their first byte": {func() { equal = stdCheckEqual(w.text, w.differs) }, func() string { return strconv.FormatBool(equal) }},
		"bytes.Equal":                {func() { equal = bytes.Equal(w.textBytes, w.same) }, func() string { return strconv.FormatBool(equal) }},
		"clear":                      {func() { clear(w.buffer) }, func() string { return strconv.Itoa(strings.Count(string(w.buffer), "\x00")) }},
		"a lookup that misses a map": {func() { _, held = w.table[w.lookup] }, func() string { return strconv.FormatBool(held) }},
		"clear of an empty map":      {func() { clear(w.empty) }, func() string { return strconv.Itoa(len(w.empty)) }},
		"bytes.Buffer growth": {func() {
			w.grown = bytes.NewBuffer(w.growth[:64:64])
			w.grown.Grow(1)
		}, func() string { return w.grown.String() + ":" + strconv.Itoa(w.grown.Cap()) }},
		"clear after growth": {func() {
			w.grown = bytes.NewBuffer(w.growth[:64:64])
			w.grown.Grow(1)
			clear(w.grown.Bytes())
		}, func() string { return strconv.Itoa(bytes.Count(w.grown.Bytes(), []byte{0})) }},
		"clear of reused capacity": {func() {
			// A runtime-sized clear exercises the entry rather than fixed-size inline zeroing.
			w.reused = append(w.reused[:0], make([]byte, len(w.reused))...)
		}, func() string { return strconv.Itoa(bytes.Count(w.reused, []byte{0})) }},
	}
	for name, input := range w.sha {
		var sum [sha256.Size]byte
		steps["sha256.Sum256 of "+name] = step{func() { sum = sha256.Sum256(input) }, func() string { return hex.EncodeToString(sum[:]) }}
	}
	return steps
}

// stdCheckAnswers are what each step of stdCheck answers, worked out by hand; the digests are
// SHA-256's of their texts, as sha256sum computes them.
var stdCheckAnswers = map[string]string{
	"strings.IndexByte":      "1000",
	"strings.Compare":        "1",
	"bytes.Compare":          "1",
	"<":                      "false",
	"copy":                   "1001",
	"append within capacity": "true",
	"==":                     "true",
	"== of texts that differ at their first byte": "false",
	"bytes.Equal":                 "true",
	"clear":                       "1001",
	"a lookup that misses a map":  "false",
	"clear of an empty map":       "0",
	"bytes.Buffer growth":         strings.Repeat("x", 64) + ":128",
	"clear after growth":          "64",
	"clear of reused capacity":    "1001",
	"sha256.Sum256 of abc":        "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad",
	"sha256.Sum256 of 1024 bytes": "2edc986847e209b4016e141a6dc8716d3207350f416969382d431539bf292e4a",
	"sha256.Sum256 of 4096 bytes": "c93eee2d0db02f10acc7460d9576e122dcf8cd53c4bf8dfcae1b3e74ebcfff5a",
}

// stdCheck is the counted child of stdCheckMode. During each count a second goroutine repeats the
// same step on inputs of its own; the count holds the first goroutine's work alone.
func stdCheck(t *testing.T) countedMeasurement {
	t.Helper()
	measuredSteps, otherSteps := newStdCheckWork().steps(), newStdCheckWork().steps()
	repeat, started, done := make(chan func()), make(chan struct{}), make(chan struct{})
	go func() {
		for do := range repeat {
			started <- struct{}{}
			for range 100 {
				do()
			}
			done <- struct{}{}
		}
	}()
	defer close(repeat)
	checks := map[string][7]uint64{}
	for _, name := range slices.Sorted(maps.Keys(measuredSteps)) {
		step := measuredSteps[name]
		repeat <- otherSteps[name].do
		<-started
		countedBuiltinStart()
		step.do()
		<-done
		checks[name] = countedBuiltinStop()
		if got, want := step.answer(), stdCheckAnswers[name]; got != want {
			t.Fatalf("%s answered %s in the counted build, want %s", name, got, want)
		}
	}
	if err := countedStatementsPrepare([]string{"pmdoc/no-such-standard-package"}); err == nil {
		t.Fatal("the statement window accepted a package with no metadata")
	}
	empty := measureCountedOperation(t, countedMeasurement{}, func() countedResult {
		for range 10 {
			countedStatementsRead()
		}
		return countedResult{text: "empty"}
	})
	if empty.Bytes != 0 || empty.Stages != (countedStages{}) {
		t.Fatalf("an empty statement window allocated %d bytes and counted %+v: its reader counts its own collection", empty.Bytes, empty.Stages)
	}
	buffer := bytes.NewBuffer(make([]byte, 64, 64))
	growth := measureCountedOperation(t, countedMeasurement{}, func() countedResult {
		buffer.Grow(1)
		return countedResult{text: "growth"}
	})
	if growth.Bytes != 128 || growth.Stages.Moved != 64 || growth.Stages.Cleared != 0 {
		t.Fatalf("bytes.Buffer growth allocated %d bytes, moved %d and cleared %d; want 128 allocated, 64 copied and no explicit clear",
			growth.Bytes, growth.Stages.Moved, growth.Stages.Cleared)
	}
	text := strings.Repeat("a", stdCheckBytes)
	window := measureCountedOperation(t, countedMeasurement{}, func() countedResult {
		found := strings.LastIndexAny(text, "#")
		return countedResult{text: strconv.Itoa(found)}
	})
	if window.Outcome != "-1" {
		t.Fatalf("strings.LastIndexAny answered %s for %d bytes that hold no '#'", window.Outcome, len(text))
	}
	otherWork := func() { strings.LastIndexAny(text, "#") }
	other := measureCountedOperation(t, countedMeasurement{}, func() countedResult {
		repeat <- otherWork
		<-started
		<-done
		return countedResult{text: "other goroutine"}
	})
	if other.Stages.StdStatements < stdCheckBytes {
		t.Fatalf("process-wide statement growth counted %d statements while another goroutine scanned %d bytes", other.Stages.StdStatements, stdCheckBytes)
	}
	if other.Stages.Std != 0 || other.Stages.Moved != 0 || other.Stages.Compared != 0 || other.Stages.Cleared != 0 || other.Stages.MapSteps != 0 || other.Stages.MapHashed != 0 || other.Stages.Spawned != 0 {
		t.Fatalf("runtime counters credited another goroutine's statement-window work: %+v", other.Stages)
	}
	return countedMeasurement{Checks: checks, Buffers: stdCheckBuffers(), Stages: window.Stages, StdImported: countedStdImported, StdImports: countedStdImports}
}

type countedBufferResult struct {
	Text, Panic string
	Capacity    int
}

func stdCheckBuffers() []countedBufferResult {
	var results []countedBufferResult
	for _, size := range []int{0, 1, 63, 64, 65, 133, 261, 2048} {
		var buffer bytes.Buffer
		for range size {
			buffer.WriteByte('x')
		}
		results = append(results, countedBufferResult{Text: buffer.String(), Capacity: buffer.Cap()})
	}
	for _, growth := range []int{-1, int(^uint(0) >> 1)} {
		result := countedBufferResult{}
		func() {
			defer func() { result.Panic = fmt.Sprint(recover()) }()
			buffer := bytes.NewBuffer(make([]byte, 64))
			buffer.Grow(growth)
		}()
		results = append(results, result)
	}
	return results
}

func TestCountedOverlayWindows(t *testing.T) {
	modules := map[string]string{"example/pmdoc": "example"}
	prepared, err := parseCountedProfile(strings.NewReader("mode: count\nstrings/strings.go:1.1,2.1 1 200\nexample/pmdoc/doc.go:1.1,2.1 2 1\n"), modules)
	if err != nil {
		t.Fatal(err)
	}
	whole, err := parseCountedProfile(strings.NewReader("mode: count\nstrings/strings.go:1.1,2.1 1 100\nexample/pmdoc/doc.go:1.1,2.1 2 2\n"), modules)
	if err != nil {
		t.Fatal(err)
	}
	op, err := countedWorkBetween(prepared, whole)
	if err != nil || op.total != 2 || op.busiest != 200 || op.busiestBlock != "strings/strings.go:1.1,2.1" {
		t.Fatalf("raw standard counters were subtracted or lost: %+v, %v", op, err)
	}
	if err := countedBuildReady(t); err != nil {
		t.Fatal(err)
	}
}
