package rechook

import (
	"encoding/json"
	"os"
	"strconv"
	"sync"
)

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
	Kind   string   `json:"kind"`
	Base   int      `json:"base"`
	Path   string   `json:"path"`
	Decls  []string `json:"decls"`
	Hashes []string `json:"hashes"`
}

type testLine struct {
	Kind    string `json:"kind"`
	Name    string `json:"name"`
	Package string `json:"package"`
	Result  string `json:"result"`
	IDs     string `json:"ids"`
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

// newRecord returns an empty record with room for every declaration registered so far.
func newRecord() *record {
	raw.mu.Lock()
	defer raw.mu.Unlock()
	return &record{marks: newBitmap(raw.total)}
}

// writeTest writes the line of a test that has ended, after the marks made outside every record.
func writeTest(name, path, result string, r *record) {
	raw.mu.Lock()
	defer raw.mu.Unlock()
	if raw.stopped {
		return
	}
	if err := appendTest(name, path, result, r.ids()); err != nil {
		stop(err)
	}
}

func appendTest(name, path, result string, ids []int) error {
	var unheld []int
	for _, p := range raw.packages {
		unheld = p.takeUnheld(unheld)
	}
	if len(unheld) > 0 {
		if err := appendLine(unheld, unattributedLine{Kind: "unattributed", IDs: encodeIDs(unheld)}); err != nil {
			return err
		}
	}
	return appendLine(ids, testLine{Kind: "test", Name: name, Package: path, Result: result, IDs: encodeIDs(ids)})
}

// appendLine writes a line that names those indices, after the lines of the packages that hold
// them and have none yet.
func appendLine(ids []int, line any) error {
	at := 0
	for _, id := range ids {
		for id >= raw.packages[at].base+len(raw.packages[at].decls) {
			at++
		}
		p := raw.packages[at]
		if p.written {
			continue
		}
		if err := write(pkgLine{Kind: "pkg", Base: p.base, Path: p.path, Decls: p.decls, Hashes: p.hashes}); err != nil {
			return err
		}
		p.written = true
	}
	return write(line)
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
