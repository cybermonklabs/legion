package routing

import (
	"cmp"
	"net/http"
	"net/url"
	"path"
	"runtime"
	"slices"
	"strings"
	"sync"
)

const (
	ProcessMux = "process"
	RouterMux  = "router"

	modulePrefix = "github.com/sjawhar/envoy/"
)

// Row describes a path, the module whose code serves it and the package that declares it,
// relative to the Envoy module. An empty Method matches every HTTP method at the mux.
type Row struct {
	Module  string `json:"module"`
	Package string `json:"package"`
	Mux     string `json:"mux"`
	Method  string `json:"method"`
	Pattern string `json:"pattern"`
	Serves  string `json:"serves"`
}

func (r Row) muxPattern() string {
	if r.Method == "" {
		return r.Pattern
	}
	return r.Method + " " + r.Pattern
}

// Path mounts a declared row. Use Mount to construct it.
type Path struct {
	row Row
}

// Pattern returns the literal path without the HTTP method.
func (p Path) Pattern() string { return p.row.Pattern }

// Mux registers HTTP handlers by their ServeMux patterns.
type Mux interface {
	Handle(string, http.Handler)
	HandleFunc(string, func(http.ResponseWriter, *http.Request))
}

// MountRecorder receives one record immediately after each successful registration through a Path.
// A recording mux can attach the row and caller to the pattern it just registered.
type MountRecorder interface {
	RecordMount(row Row, mounterPackage string)
}

// Handle mounts handler at the declared path.
func (p Path) Handle(mux Mux, handler http.Handler) {
	mux.Handle(p.row.muxPattern(), handler)
	if recorder, ok := mux.(MountRecorder); ok {
		recorder.RecordMount(p.row, callerPackage(2))
	}
}

// HandleFunc mounts handler at the declared path.
func (p Path) HandleFunc(mux Mux, handler func(http.ResponseWriter, *http.Request)) {
	mux.HandleFunc(p.row.muxPattern(), handler)
	if recorder, ok := mux.(MountRecorder); ok {
		recorder.RecordMount(p.row, callerPackage(2))
	}
}

type table struct {
	mu      sync.Mutex
	pending map[[3]string]Row
	sorted  []Row // non-nil after the first read, even if there are no rows
}

var registry table

// Mount declares a path from the calling package, served by module's code. It panics after the
// first read or if the mux, method and pattern already have a row. Call Mount in a package
// variable initializer.
func Mount(module, mux, method, pattern, serves string) Path {
	return registry.mount(1, module, mux, method, pattern, serves)
}

func (t *table) mount(skip int, module, mux, method, pattern, serves string) Path {
	row := Row{Module: module, Package: callerPackage(skip + 2), Mux: mux, Method: method, Pattern: pattern, Serves: serves}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.sorted != nil {
		panic("routing: declaration after the first read: " + row.Package + " on " + mux + ": " + row.muxPattern())
	}
	key := [3]string{mux, method, pattern}
	if _, exists := t.pending[key]; exists {
		panic("routing: duplicate declaration: " + row.Package + " on " + mux + ": " + row.muxPattern())
	}
	if t.pending == nil {
		t.pending = make(map[[3]string]Row)
	}
	t.pending[key] = row
	return Path{row: row}
}

// All seals the table and returns a copy of its rows in mux, pattern and method order.
func All() []Row { return registry.all() }

func (t *table) all() []Row {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.sorted == nil {
		t.sorted = make([]Row, 0, len(t.pending))
		for _, row := range t.pending {
			t.sorted = append(t.sorted, row)
		}
		slices.SortFunc(t.sorted, func(a, b Row) int {
			if order := cmp.Compare(a.Mux, b.Mux); order != 0 {
				return order
			}
			if order := cmp.Compare(a.Pattern, b.Pattern); order != 0 {
				return order
			}
			return cmp.Compare(a.Method, b.Method)
		})
		t.pending = nil
	}
	return slices.Clone(t.sorted)
}

func callerPackage(skip int) string {
	pc, file, _, ok := runtime.Caller(skip)
	if !ok {
		panic("routing: cannot identify the calling package")
	}
	name := runtime.FuncForPC(pc).Name()
	// The first dot after the last slash separates the package from the function.
	start := strings.LastIndexByte(name, '/') + 1
	dot := strings.IndexByte(name[start:], '.')
	if dot < 0 {
		panic("routing: cannot identify the calling package in " + name)
	}
	pkg, err := url.PathUnescape(name[:start+dot])
	if err != nil {
		panic("routing: invalid calling package in " + name)
	}
	if pkg == "main" {
		// Go uses main as the symbol prefix for commands, including in their test binaries.
		// The caller's file retains cmd/<name> with and without -trimpath.
		dir := path.Dir(file)
		if command, ok := strings.CutPrefix(dir, modulePrefix); ok {
			return command
		}
		if i := strings.LastIndex(dir, "/cmd/"); i >= 0 {
			return dir[i+1:]
		}
		panic("routing: cannot identify the command in " + file)
	}
	return strings.TrimPrefix(pkg, modulePrefix)
}
