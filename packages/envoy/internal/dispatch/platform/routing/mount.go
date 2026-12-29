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

	modulePrefix = "github.com/cybermonklabs/legion/packages/envoy/"
)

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

type Path struct {
	row Row
}

func (p Path) Pattern() string { return p.row.Pattern }

type Mux interface {
	Handle(string, http.Handler)
	HandleFunc(string, func(http.ResponseWriter, *http.Request))
}

type MountRecorder interface {
	RecordMount(row Row, mounterPackage string)
}

func (p Path) Handle(mux Mux, handler http.Handler) {
	mux.Handle(p.row.muxPattern(), handler)
	if recorder, ok := mux.(MountRecorder); ok {
		recorder.RecordMount(p.row, callerPackage(2))
	}
}

func (p Path) HandleFunc(mux Mux, handler func(http.ResponseWriter, *http.Request)) {
	mux.HandleFunc(p.row.muxPattern(), handler)
	if recorder, ok := mux.(MountRecorder); ok {
		recorder.RecordMount(p.row, callerPackage(2))
	}
}

type table struct {
	mu      sync.Mutex
	pending map[[3]string]Row
	sorted  []Row
}

var registry table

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
