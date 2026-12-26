package docs

import (
	"strings"
	"sync"
	"testing"
)

type rowGroups map[string][]string

type rowRunner struct {
	mine     map[string]bool
	owner    map[string]string
	prefix   string
	mu       *sync.Mutex
	seen     map[string]bool
	declared map[string]*testing.T
}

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
	runner := rowRunner{mine: map[string]bool{}, owner: owner, mu: &sync.Mutex{}, seen: map[string]bool{}, declared: map[string]*testing.T{}}
	for _, row := range rows {
		runner.mine[row] = true
	}
	t.Cleanup(func() {
		if t.Skipped() {
			return
		}
		runner.mu.Lock()
		defer runner.mu.Unlock()
	nextRow:
		for _, row := range rows {
			for end := strings.LastIndex(row, "/"); end >= 0; end = strings.LastIndex(row[:end], "/") {
				if group, declared := runner.declared[row[:end+1]]; declared && (group == nil || group.Skipped()) {
					continue nextRow
				}
			}
			if !runner.seen[row] {
				t.Errorf("%s's group lists the row %q, which the body does not declare", t.Name(), row)
			}
		}
	})
	return runner
}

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

func (r rowRunner) within(t *testing.T, name string, f func(t *testing.T, rows rowRunner)) {
	t.Helper()
	below := r
	below.prefix = r.prefix + name + "/"
	r.mu.Lock()
	r.declared[below.prefix] = nil
	r.mu.Unlock()
	for row := range r.mine {
		if strings.HasPrefix(row, below.prefix) {
			t.Run(name, func(t *testing.T) {
				r.mu.Lock()
				r.declared[below.prefix] = t
				r.mu.Unlock()
				f(t, below)
			})
			return
		}
	}
	for row := range r.owner {
		if strings.HasPrefix(row, below.prefix) {
			return
		}
	}
	t.Errorf("no group lists a row below %q", below.prefix)
}
