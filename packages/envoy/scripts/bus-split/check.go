package main

import (
	"fmt"
	"io"
	"maps"
	"path"
	"slices"
)

// A located is a declaration and the path of the file that holds it.
type located struct {
	file string
	declaration
}

func (d located) id() string { return d.key + "\x00" + d.text }

// A multiset counts each declaration by its key and text, and keeps one of each to name it by.
type multiset struct {
	count map[string]int
	named map[string]located
}

func multisetOf(declarations []located) multiset {
	m := multiset{count: map[string]int{}, named: map[string]located{}}
	for _, d := range declarations {
		m.count[d.id()]++
		m.named[d.id()] = d
	}
	return m
}

// minus is each declaration m holds more copies of than o, once for each copy more, in key order.
func (m multiset) minus(o multiset) []located {
	var more []located
	for _, id := range slices.Sorted(maps.Keys(m.count)) {
		for range m.count[id] - o.count[id] {
			more = append(more, m.named[id])
		}
	}
	return more
}

// busDeclarations are the declarations of sources, each a Go file's path and text.
func busDeclarations(sources map[string][]byte) ([]located, error) {
	var all []located
	for _, file := range slices.Sorted(maps.Keys(sources)) {
		g, err := parseGo(file, sources[file])
		if err != nil {
			return nil, err
		}
		for _, d := range g.declarations {
			all = append(all, located{file: file, declaration: d})
		}
	}
	return all, nil
}

// check prints "move only" and reports true where after holds the declarations of package bus's
// sources that before holds, each with its text, and the same file at every other path but the
// package's BUILD.bazel, its tests included. Otherwise it prints each difference.
func check(r repository, before, after string, stdout io.Writer) (bool, error) {
	var paths [2]map[string]string
	var declarations [2]multiset
	for i, rev := range []string{before, after} {
		commit, err := r.commit(rev)
		if err != nil {
			return false, err
		}
		entries, err := r.entries(commit, true)
		if err != nil {
			return false, err
		}
		paths[i] = map[string]string{}
		var objects []string
		for _, e := range entries {
			switch {
			case path.Dir(e.path) == busDir && goSource(e):
				objects = append(objects, e.object)
			case e.path != busDir+"/BUILD.bazel":
				paths[i][e.path] = e.mode + " " + e.object
			}
		}
		blobs, err := r.blobs(objects)
		if err != nil {
			return false, err
		}
		sources := map[string][]byte{}
		for _, e := range entries {
			if path.Dir(e.path) == busDir && goSource(e) {
				sources[e.path] = blobs[e.object]
			}
		}
		found, err := busDeclarations(sources)
		if err != nil {
			return false, fmt.Errorf("at %s: %w", rev, err)
		}
		declarations[i] = multisetOf(found)
	}
	var lines []string
	for _, p := range slices.Sorted(maps.Keys(paths[0])) {
		if other, ok := paths[1][p]; !ok {
			lines = append(lines, "only before: "+p)
		} else if other != paths[0][p] {
			lines = append(lines, "changed: "+p)
		}
	}
	for _, p := range slices.Sorted(maps.Keys(paths[1])) {
		if _, ok := paths[0][p]; !ok {
			lines = append(lines, "only after: "+p)
		}
	}
	for _, d := range declarations[0].minus(declarations[1]) {
		lines = append(lines, fmt.Sprintf("only before: declaration %s in %s", d.key, d.file))
	}
	for _, d := range declarations[1].minus(declarations[0]) {
		lines = append(lines, fmt.Sprintf("only after: declaration %s in %s", d.key, d.file))
	}
	if len(lines) == 0 {
		fmt.Fprintln(stdout, "move only")
		return true, nil
	}
	for _, line := range lines {
		fmt.Fprintln(stdout, line)
	}
	return false, nil
}
