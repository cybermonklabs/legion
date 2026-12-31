package oplimit

import (
	"cmp"
	"net/url"
	"path"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const modulePrefix = "github.com/cybermonklabs/legion/packages/envoy/"

type Limit struct {
	name, value, bounds string
}

func Count(name string, n int, bounds string) Limit {
	return Limit{name: name, value: strconv.Itoa(n), bounds: bounds}
}

func Duration(name string, d time.Duration, bounds string) Limit {
	return Limit{name: name, value: d.String(), bounds: bounds}
}

type Row struct {
	Package string `json:"package"`
	Name    string `json:"name"`
	Value   string `json:"value"`
	Bounds  string `json:"bounds"`
}

type table struct {
	mu      sync.Mutex
	pending map[[2]string]Limit
	sorted  []Row
}

var registry table

func Declare(limits ...Limit) struct{} {
	registry.declare(1, limits...)
	return struct{}{}
}

func All() []Row {
	return registry.all()
}

func (t *table) declare(skip int, limits ...Limit) {
	pc, file, _, ok := runtime.Caller(1 + skip)
	if !ok {
		panic("oplimit: cannot identify the declaring package")
	}
	pkg := callerPackage(runtime.FuncForPC(pc).Name(), file)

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

func callerPackage(name, file string) string {
	start := strings.LastIndexByte(name, '/') + 1
	dot := strings.IndexByte(name[start:], '.')
	if dot < 0 {
		panic("oplimit: cannot identify the declaring package in " + name)
	}
	pkg, err := url.PathUnescape(name[:start+dot])
	if err != nil {
		panic("oplimit: invalid declaring package in " + name)
	}
	if pkg == "main" {
		dir := path.Dir(file)
		if command, ok := strings.CutPrefix(dir, modulePrefix); ok {
			return command
		}
		if i := strings.LastIndex(dir, "/cmd/"); i >= 0 {
			return dir[i+1:]
		}
		panic("oplimit: cannot identify the command in " + file)
	}
	return strings.TrimPrefix(pkg, modulePrefix)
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
