// Package oplimit lists the operating limits declared by packages in a build.
package oplimit

import (
	"cmp"
	"net/url"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const modulePrefix = "github.com/sjawhar/envoy/"

// Limit is a named count or duration. Use Count or Duration to construct it.
type Limit struct {
	name, value, bounds string
}

// Count records an integer in decimal notation.
func Count(name string, n int, bounds string) Limit {
	return Limit{name: name, value: strconv.Itoa(n), bounds: bounds}
}

// Duration records a duration in Go's duration notation.
func Duration(name string, d time.Duration, bounds string) Limit {
	return Limit{name: name, value: d.String(), bounds: bounds}
}

// Row is a limit with the import path of its declaring package, relative to the Envoy module.
type Row struct {
	Package string `json:"package"`
	Name    string `json:"name"`
	Value   string `json:"value"`
	Bounds  string `json:"bounds"`
}

type table struct {
	mu      sync.Mutex
	pending map[[2]string]Limit
	sorted  []Row // non-nil after the first read, even if there are no rows
}

var registry table

// Declare adds limits from the calling package. It panics after the first read or
// if the package declares a name twice. A package can call it in a variable initializer.
func Declare(limits ...Limit) struct{} {
	registry.declare(1, limits...)
	return struct{}{}
}

// All seals the registry and returns a copy of its rows in package and name order.
func All() []Row {
	return registry.all()
}

// skip is the number of frames between declare and the declaring package.
func (t *table) declare(skip int, limits ...Limit) {
	pc, _, _, ok := runtime.Caller(1 + skip)
	if !ok {
		panic("oplimit: cannot identify the declaring package")
	}
	fullName := runtime.FuncForPC(pc).Name()
	// The package separator is the first dot after the last slash, not the dot
	// in the hostname or the last dot in an initializer such as pkg.init.0.
	start := strings.LastIndexByte(fullName, '/') + 1
	dot := strings.IndexByte(fullName[start:], '.')
	if dot < 0 {
		panic("oplimit: cannot identify the declaring package in " + fullName)
	}
	// The linker escapes dots in the last component of an import path.
	path, err := url.PathUnescape(fullName[:start+dot])
	if err != nil {
		panic("oplimit: invalid declaring package in " + fullName)
	}
	pkg := strings.TrimPrefix(path, modulePrefix)

	t.mu.Lock()
	defer t.mu.Unlock()
	for _, limit := range limits {
		if t.sorted != nil {
			panic("oplimit: declaration after the first read: " + pkg + "/" + limit.name)
		}
		if limit.value == "" {
			panic("oplimit: declare a limit with Count or Duration: " + pkg + "/" + limit.name)
		}
		key := [2]string{pkg, limit.name}
		if _, exists := t.pending[key]; exists {
			panic("oplimit: duplicate declaration: " + pkg + "/" + limit.name)
		}
		if t.pending == nil {
			t.pending = make(map[[2]string]Limit, len(limits))
		}
		t.pending[key] = limit
	}
}

func (t *table) all() []Row {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.sorted == nil {
		t.sorted = make([]Row, 0, len(t.pending))
		for key, limit := range t.pending {
			t.sorted = append(t.sorted, Row{Package: key[0], Name: limit.name, Value: limit.value, Bounds: limit.bounds})
		}
		slices.SortFunc(t.sorted, func(a, b Row) int {
			if order := cmp.Compare(a.Package, b.Package); order != 0 {
				return order
			}
			return cmp.Compare(a.Name, b.Name)
		})
		t.pending = nil
	}
	return slices.Clone(t.sorted)
}
