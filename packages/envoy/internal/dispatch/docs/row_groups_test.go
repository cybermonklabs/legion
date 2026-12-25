package docs

import (
	"strings"
	"sync"
	"testing"
)

// rowGroups splits the rows of one test body between top-level tests: it maps each top-level test's
// name to the rows it runs, each row the path of its t.Run names below the test, written as the
// test gives them. Each Bazel part of a body runs one top-level test, so a body that holds more work
// than one small target's minute keeps every row, run once, by one of its tests.
type rowGroups map[string][]string

// rowRunner runs the rows of its top-level test's group and declines the rest. Every row a body
// declares must be in exactly one group, and every row a group lists must be declared by the body,
// or the test fails, so a renamed, added or dropped row cannot leave a row run by no test. A row
// below a within is checked only where that within's function ran and was not skipped, since a
// -run filter that leaves the within out, or a skip inside it, declares none of its later rows.
type rowRunner struct {
	mine    map[string]bool
	owner   map[string]string
	prefix  string
	mu      *sync.Mutex
	seen    map[string]bool
	entered map[string]bool
}

// runner returns t's runner over groups, t being one of the top-level tests groups names.
func (groups rowGroups) runner(t *testing.T) rowRunner {
	t.Helper()
	rows, ok := groups[t.Name()]
	if !ok {
		t.Fatalf("no group of rows is %s's", t.Name())
	}
	owner := map[string]string{}
	for test, listed := range groups {
		for _, row := range listed {
			if other, twice := owner[row]; twice {
				t.Fatalf("the row %q is in the groups of %s and %s", row, other, test)
			}
			owner[row] = test
		}
	}
	runner := rowRunner{mine: map[string]bool{}, owner: owner, mu: &sync.Mutex{}, seen: map[string]bool{}, entered: map[string]bool{"": true}}
	for _, row := range rows {
		runner.mine[row] = true
	}
	t.Cleanup(func() {
		if t.Skipped() {
			return
		}
		runner.mu.Lock()
		defer runner.mu.Unlock()
		for _, row := range rows {
			if !runner.entered[row[:strings.LastIndex(row, "/")+1]] {
				continue
			}
			if !runner.seen[row] {
				t.Errorf("%s's group lists the row %q, which the body does not declare", t.Name(), row)
			}
		}
	})
	return runner
}

// run declares the row name below the runner's prefix and runs it as t.Run(name, f) where it is in
// the runner's group.
func (r rowRunner) run(t *testing.T, name string, f func(t *testing.T)) {
	t.Helper()
	row := r.prefix + name
	r.mu.Lock()
	r.seen[row] = true
	r.mu.Unlock()
	if _, ok := r.owner[row]; !ok {
		t.Errorf("the row %q is in no group", row)
		return
	}
	if r.mine[row] {
		t.Run(name, f)
	}
}

// within runs t.Run(name, f) where a row below name is in the runner's group, giving f the runner
// for the rows below name.
func (r rowRunner) within(t *testing.T, name string, f func(t *testing.T, rows rowRunner)) {
	t.Helper()
	below := r
	below.prefix = r.prefix + name + "/"
	for row := range r.mine {
		if strings.HasPrefix(row, below.prefix) {
			t.Run(name, func(t *testing.T) {
				defer func() {
					if !t.Skipped() {
						r.mu.Lock()
						r.entered[below.prefix] = true
						r.mu.Unlock()
					}
				}()
				f(t, below)
			})
			return
		}
	}
}
