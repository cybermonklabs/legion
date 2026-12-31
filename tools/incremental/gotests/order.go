package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/analysis"
)

// A test that does not call t.Parallel counts on it that nothing of its package runs beside it: it can need a port or a file
// for itself. So the tests of a package run as go test runs them, though each has a process of its own: first those that do
// not call t.Parallel, one after the other in the order of the source; then those that do, beside each other; then the
// fuzz targets and the examples, one after the other.

// orderOf gives the tests of a binary in the order of its source, and those of them that surely call t.Parallel: as their
// first statement, for what a test does before that call runs alone too.
func orderOf(b *analysis.Binary) (order, parallel []string, err error) {
	surely := map[string]bool{}
	for _, path := range []string{b.Path, b.Path + "_test"} {
		for _, p := range b.Packages {
			if p.Path != path {
				continue
			}
			files := slices.DeleteFunc(slices.Clone(p.GoFiles), func(file string) bool { return !strings.HasSuffix(file, "_test.go") })
			slices.SortFunc(files, func(x, y string) int { return strings.Compare(filepath.Base(x), filepath.Base(y)) })
			for _, file := range files {
				parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.SkipObjectResolution)
				if err != nil {
					return nil, nil, err
				}
				for _, d := range parsed.Decls {
					f, is := d.(*ast.FuncDecl)
					if !is || f.Recv != nil || !slices.Contains(b.Tests, f.Name.Name) {
						continue
					}
					// Both test packages can hold a test of this name, and both run in one process.
					name := f.Name.Name
					if !slices.Contains(order, name) {
						order = append(order, name)
						surely[name] = true
					}
					surely[name] = surely[name] && startsParallel(f)
				}
			}
		}
	}
	for _, name := range order {
		if surely[name] {
			parallel = append(parallel, name)
		}
	}
	return order, parallel, nil
}

func startsParallel(f *ast.FuncDecl) bool {
	if !strings.HasPrefix(f.Name.Name, "Test") || f.Body == nil || len(f.Body.List) == 0 || len(f.Type.Params.List) != 1 || len(f.Type.Params.List[0].Names) != 1 {
		return false
	}
	statement, is := f.Body.List[0].(*ast.ExprStmt)
	if !is {
		return false
	}
	call, is := statement.X.(*ast.CallExpr)
	if !is {
		return false
	}
	method, is := call.Fun.(*ast.SelectorExpr)
	if !is || method.Sel.Name != "Parallel" {
		return false
	}
	of, is := method.X.(*ast.Ident)
	return is && of.Name == f.Type.Params.List[0].Names[0].Name
}

// stage is a part of the order: its processes run beside each other, or one after the other.
type stage struct {
	batches  [][]string
	parallel bool
}

// stagesOf gives the order of these tests. The tests of one process bring themselves into it.
func stagesOf(b *analysis.Binary, names []string, together bool) []stage {
	if together {
		return []stage{{batches: batches(names, true)}}
	}
	names = slices.Clone(names)
	at := func(name string) int {
		if i := slices.Index(b.Turns, name); i >= 0 {
			return i
		}
		return len(b.Turns)
	}
	slices.SortStableFunc(names, func(x, y string) int { return at(x) - at(y) })
	out := []stage{{}, {parallel: true}, {}, {}}
	for _, name := range names {
		i := 0
		switch {
		case strings.HasPrefix(name, "Example"):
			i = 3
		case strings.HasPrefix(name, "Fuzz"):
			i = 2
		case slices.Contains(b.Parallel, name):
			i = 1
		}
		out[i].batches = append(out[i].batches, []string{name})
	}
	return slices.DeleteFunc(out, func(s stage) bool { return len(s.batches) == 0 })
}

// limits are how long one process may take, and how many tests that call t.Parallel run beside each other in several processes. A
// test can ask for the first, and for the second where the user gave it: go test tells it to a test only then.
type limits struct {
	time     time.Duration
	parallel int
	given    bool
}

// String is what a test can know of them.
func (l limits) String() string {
	if !l.given {
		return l.time.String()
	}
	return fmt.Sprintf("%s, %d at once", l.time, l.parallel)
}

// turn keeps the tests of one package in this order also where the engine asks for them in several requests at once.
type turn struct {
	// alone is held for writing by a test that runs alone, and for reading by each that others may run beside.
	alone sync.RWMutex
	// slots holds one for each further test that may now run beside those that call t.Parallel. A TestMain can change how many go test
	// runs at once, so there is one until a process of the package has said the number.
	slots chan struct{}
	heard sync.Once
}

// mostAtOnce is more than any machine runs at once.
const mostAtOnce = 1 << 16

func (p *plugin) turnOf(name string) *turn {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.turns == nil {
		p.turns = map[string]*turn{}
	}
	if p.turns[name] == nil {
		t := &turn{slots: make(chan struct{}, mostAtOnce)}
		t.slots <- struct{}{}
		p.turns[name] = t
	}
	return p.turns[name]
}

// take waits until a process of a stage may run, and gives what ends its turn.
func (t *turn) take(parallel bool) (done func()) {
	if !parallel {
		t.alone.Lock()
		return t.alone.Unlock
	}
	<-t.slots
	t.alone.RLock()
	return func() {
		t.alone.RUnlock()
		t.slots <- struct{}{}
	}
}

// hear takes how many tests of the package may run beside each other. The first number holds, as for go test, which has one process.
func (t *turn) hear(most int) {
	t.heard.Do(func() {
		for range min(most, mostAtOnce) - 1 {
			t.slots <- struct{}{}
		}
	})
}
