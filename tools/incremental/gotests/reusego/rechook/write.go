package rechook

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
)

var started atomic.Bool

// whole says that this process was given LEGION_RECORD_WHOLE.
var whole bool

// A process given LEGION_RECORD_WHOLE writes what no test holds from its start on, and not only from
// its first test on. So the file of a process that begins no test shows what that process ran.
func init() {
	whole = os.Getenv("LEGION_RECORD_WHOLE") != ""
	started.Store(whole)
}

var raw = struct {
	dir string

	// Nothing that runs under mu may ask what is told to Saw, because Saw waits for mu.
	mu       sync.Mutex
	file     *os.File
	packages []*Pkg
	total    int
	stopped  bool
	// seenBefore says that what was seen before the first test is written.
	seenBefore bool
}{dir: marksDir()}

// marksDir is the directory of the marks as an absolute path without "." or "..", whatever the variable
// says, because a test can change the directory that the process is in before the first line is written.
func marksDir() string {
	dir := os.Getenv("LEGION_RECORD_RAW")
	if dir == "" {
		return ""
	}
	if !filepath.IsAbs(dir) {
		// os.Getwd looks at what $PWD names, and that would count as a look of the program.
		at, err := syscall.Getwd()
		if err != nil {
			panic("rechook: LEGION_RECORD_RAW names " + dir + ", and the process has no directory to read that against: " + err.Error())
		}
		dir = at + "/" + dir
	}
	return filepath.Clean(dir)
}

type pkgLine struct {
	Kind    string   `json:"kind"`
	Base    int      `json:"base"`
	Path    string   `json:"path"`
	Skipped int      `json:"skipped,omitempty"`
	Decls   []string `json:"decls"`
	Hashes  []string `json:"hashes"`
	// Unseen[i] is the kinds of operation declaration i makes that Go's test logger does not
	// report, comma-separated and empty where it makes none. A reader of the raw files then
	// classifies a test's declarations by the rewriter's own reading rather than its own.
	Unseen []string `json:"unseen"`
}

type testLine struct {
	Kind    string   `json:"kind"`
	Parts   []string `json:"parts"`
	Package string   `json:"package"`
	Result  Result   `json:"result"`
	IDs     string   `json:"ids"`
	Seen    []Seen   `json:"seen,omitempty"`
}

type limitLine struct {
	Kind     string `json:"kind"`
	Parallel int    `json:"parallel"`
}

type unattributedLine struct {
	Kind string `json:"kind"`
	IDs  string `json:"ids"`
	Seen []Seen `json:"seen,omitempty"`
}

var limited sync.Once

// writeLimit writes how many tests that call t.Parallel run beside each other here. The testing package takes that number as it
// starts the tests, so a TestMain has set it before the first test begins, and nothing that a test sets changes it.
func writeLimit() {
	given := flag.Lookup("test.parallel")
	if !whole || given == nil {
		return
	}
	n, err := strconv.Atoi(given.Value.String())
	if err != nil {
		return
	}
	raw.mu.Lock()
	defer raw.mu.Unlock()
	if raw.stopped {
		return
	}
	if err := write(limitLine{Kind: "limit", Parallel: n}); err != nil {
		stop(err)
	}
}

func register(p *Pkg) {
	raw.mu.Lock()
	defer raw.mu.Unlock()
	p.base = raw.total
	raw.total += len(p.decls)
	raw.packages = append(raw.packages, p)
}

func newMarks() bitmap {
	raw.mu.Lock()
	defer raw.mu.Unlock()
	return newBitmap(raw.total)
}

func writeTest(r *record, result Result) {
	raw.mu.Lock()
	defer raw.mu.Unlock()
	if raw.stopped {
		return
	}
	ids := r.ids()
	if r.up != nil {
		unfit(r.up.absorb(r))
		r.up.seenBelow = slices.Concat(r.up.seenBelow, r.seenBelow, r.seen.list())
	}
	if err := appendTest(r, result, ids); err != nil {
		stop(err)
	}
}

func unfit(ids []int) {
	at := 0
	for _, id := range ids {
		for at < len(raw.packages) && id >= raw.packages[at].base+len(raw.packages[at].decls) {
			at++
		}
		if at < len(raw.packages) {
			raw.packages[at].unheld.set(id - raw.packages[at].base)
		}
	}
}

func reportUnheld(p *Pkg, i int) {
	raw.mu.Lock()
	defer raw.mu.Unlock()
	if raw.stopped || p.reported[i>>6]&(1<<(i&63)) != 0 {
		return
	}
	p.reported[i>>6] |= 1 << (i & 63)
	ids := []int{p.base + i}
	if err := appendLine(ids, unattributedLine{Kind: "unattributed", IDs: encodeIDs(ids)}); err != nil {
		stop(err)
	}
}

func appendTest(r *record, result Result, ids []int) error {
	if err := appendHoles(); err != nil {
		return err
	}
	var unheld []int
	for _, p := range raw.packages {
		unheld = p.takeUnheld(unheld)
	}
	if len(unheld) > 0 {
		if err := appendLine(unheld, unattributedLine{Kind: "unattributed", IDs: encodeIDs(unheld)}); err != nil {
			return err
		}
	}
	if !raw.seenBefore {
		raw.seenBefore = true
		if seen := unheldSeen.list(); len(seen) > 0 {
			if err := write(unattributedLine{Kind: "unattributed", Seen: seen}); err != nil {
				return err
			}
		}
	}
	if late != nil {
		if seen := late(); len(seen) > 0 {
			if err := write(unattributedLine{Kind: "unattributed", Seen: seen}); err != nil {
				return err
			}
		}
	}
	return appendLine(ids, testLine{Kind: "test", Parts: r.parts, Package: r.path, Result: result, IDs: encodeIDs(ids), Seen: r.everSeen()})
}

func appendHoles() error {
	for _, p := range raw.packages {
		if p.skipped == 0 || p.written {
			continue
		}
		if err := writePkg(p); err != nil {
			return err
		}
	}
	return nil
}

func appendLine(ids []int, line any) error {
	at := 0
	for _, id := range ids {
		for id >= raw.packages[at].base+len(raw.packages[at].decls) {
			at++
		}
		if p := raw.packages[at]; !p.written {
			if err := writePkg(p); err != nil {
				return err
			}
		}
	}
	return write(line)
}

func writePkg(p *Pkg) error {
	if err := write(pkgLine{Kind: "pkg", Base: p.base, Path: p.path, Skipped: p.skipped, Decls: p.decls, Hashes: p.hashes, Unseen: p.unseen}); err != nil {
		return err
	}
	p.written = true
	return nil
}

func write(line any) error {
	data, err := json.Marshal(line)
	if err != nil {
		return err
	}
	if raw.file == nil {
		if raw.file, err = create(); err != nil {
			return err
		}
	}
	_, err = raw.file.Write(append(data, '\n'))
	return err
}

// create makes this process's file. It asks the kernel itself. The os package would tell Go's test log, and go test would
// take the file for one that the test read.
func create() (*os.File, error) {
	for at, c := range raw.dir + "/" {
		if c == '/' && at > 0 {
			_ = syscall.Mkdir(raw.dir[:at], 0o755) // Open says whether the directory is there.
		}
	}
	path := raw.dir + "/" + strconv.Itoa(os.Getpid()) + ".jsonl"
	for {
		fd, err := syscall.Open(path, syscall.O_WRONLY|syscall.O_CREAT|syscall.O_EXCL|syscall.O_CLOEXEC, 0o644)
		if err == nil {
			return os.NewFile(uintptr(fd), path), nil
		}
		if err != syscall.EINTR {
			return nil, &os.PathError{Op: "open", Path: path, Err: err}
		}
	}
}

func stop(cause error) {
	raw.stopped = true
	os.Stderr.WriteString("rechook: this process records nothing: " + cause.Error() + "\n")
	if raw.file == nil {
		return
	}
	raw.file.Close()
	if err := os.Remove(raw.file.Name()); err != nil {
		panic("rechook: a raw file that lacks a line cannot be removed: " + err.Error())
	}
}
