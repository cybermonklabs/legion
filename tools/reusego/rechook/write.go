package rechook

import (
	"encoding/json"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
)

// started says whether a test of the process has begun. Before the first one, the declarations
// that run where no record is held are the process's initialization, which are many and which the
// first test's end writes in one line. Afterwards each one is written as it is first marked,
// because the test it counts for can be the last of the process and nothing of this package runs
// as a process ends.
var started atomic.Bool

// raw is the file this process writes and the packages it numbers, in the order of their bases.
// dir is set before any other package of the process initializes and never changes.
var raw = struct {
	dir string

	mu       sync.Mutex
	file     *os.File
	packages []*Pkg
	total    int
	stopped  bool
}{dir: os.Getenv("LEGION_RECORD_RAW")}

type pkgLine struct {
	Kind    string   `json:"kind"`
	Base    int      `json:"base"`
	Path    string   `json:"path"`
	Skipped int      `json:"skipped,omitempty"`
	Decls   []string `json:"decls"`
	Hashes  []string `json:"hashes"`
}

type testLine struct {
	Kind    string   `json:"kind"`
	Parts   []string `json:"parts"`
	Package string   `json:"package"`
	Result  Result   `json:"result"`
	IDs     string   `json:"ids"`
}

type unattributedLine struct {
	Kind string `json:"kind"`
	IDs  string `json:"ids"`
}

// register gives p the next indices of the process.
func register(p *Pkg) {
	raw.mu.Lock()
	defer raw.mu.Unlock()
	p.base = raw.total
	raw.total += len(p.decls)
	raw.packages = append(raw.packages, p)
}

// newMarks returns an empty bitmap with room for every declaration registered so far.
func newMarks() bitmap {
	raw.mu.Lock()
	defer raw.mu.Unlock()
	return newBitmap(raw.total)
}

// writeTest gives the record of a test that has ended to the test around it and writes its line,
// after the marks made outside every record.
func writeTest(r *record, result Result) {
	raw.mu.Lock()
	defer raw.mu.Unlock()
	if raw.stopped {
		return
	}
	ids := r.ids()
	if r.up != nil {
		unfit(r.up.absorb(r))
	}
	if err := appendTest(r, result, ids); err != nil {
		stop(err)
	}
}

// unfit marks the declarations of a child's record that its parent's has no room for as held by
// no record, so that they count for every test of the file rather than for none.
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

// reportUnheld writes the line of one declaration that ran where no record was held, unless the
// end of a test wrote it first.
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
	return appendLine(ids, testLine{Kind: "test", Parts: r.parts, Package: r.path, Result: result, IDs: encodeIDs(ids)})
}

// appendHoles writes the line of each package that holds a declaration the rewriter could not
// mark, whether or not a test marked anything of it. Such a declaration runs with no trace, so a
// reader has to see that the package is in the process at all.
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

// appendLine writes a line that names those indices, after the lines of the packages that hold
// them and have none yet.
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
	if err := write(pkgLine{Kind: "pkg", Base: p.base, Path: p.path, Skipped: p.skipped, Decls: p.decls, Hashes: p.hashes}); err != nil {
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

// create makes the file of this process. It refuses one that is there already: that is the file
// of an earlier process of the same id, whose indices mean other declarations.
func create() (*os.File, error) {
	if err := os.MkdirAll(raw.dir, 0o755); err != nil {
		return nil, err
	}
	path := raw.dir + string(os.PathSeparator) + strconv.Itoa(os.Getpid()) + ".jsonl"
	return os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
}

// stop ends the recording of this process and removes its file. A reader cannot see that a line
// is missing, so a file without one would pass off records that lack marks as whole ones. A test
// with no record is only run again.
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
