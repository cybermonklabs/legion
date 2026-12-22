package testsleep

import (
	"maps"
	"path"
	"slices"
	"strings"
)

// A list line follows its file through the maps of RegistryDir: the line's path is replayed through
// each map in order (replay), on the paths each stage has, not the tree's, and only the paths the
// replay ends on are looked up in the tree.

// replay answers the paths that the maps of moves, in order, take start to. A rename moves each
// path at or below a source to the same place at or below its destination; a declaration extract
// moves each test file it names to its own destination, and adds the file that receives the
// declarations for each non-test file of its source package, which stays; a split adds each .go
// file of the tree (s) under its destinations, and its shared file stays. Where held, start is a
// file the tree still holds, which a rename or an extract that would move start itself does not
// move: such a path names the file the tree holds, and a map that kept its source still applies.
func (s Scope) replay(start string, moves []move, held bool) map[string]bool {
	at := map[string]bool{start: true}
	for index, m := range moves {
		next := map[string]bool{}
		for p := range at {
			stays := held && p == start
			switch m.Kind {
			case "file_rename":
				moved := false
				for i, source := range m.Sources {
					if rest, ok := under(p, source); ok && !stays {
						next[m.Destinations[i]+rest], moved = true, true
						break
					}
				}
				if !moved {
					next[p] = true
				}
			case "go_decl_extract":
				moved := false
				for i := 1; i < len(m.Sources); i++ {
					if p == m.Sources[i] && !stays {
						next[m.Destinations[i]], moved = true, true
					}
				}
				if !moved {
					next[p] = true
				}
				if path.Dir(p) == m.Sources[0] && !strings.HasSuffix(p, "_test.go") {
					next[m.Destinations[0]] = true
				}
			case "file_split":
				next[p] = true
				if p == m.Sources[0] {
					for _, piece := range s.splitPieces(m.Destinations, moves[index+1:]) {
						next[piece] = true
					}
				}
			}
		}
		at = next
	}
	return at
}

// splitPieces answers the paths a split whose destinations are dests put files at, as the split's
// own step has them: each .go file of the tree walked back through later, the maps after the split
// (backward), at each path at or below a destination it reaches. The maps after the split then
// carry each piece forward to where the tree holds it.
func (s Scope) splitPieces(dests []string, later []move) []string {
	pieces := map[string]bool{}
	for _, file := range s.sorted {
		if !strings.HasSuffix(file, ".go") {
			continue
		}
		for _, p := range backward(file, later) {
			if slices.ContainsFunc(dests, func(dir string) bool { return strings.HasPrefix(p, dir+"/") }) {
				pieces[p] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(pieces))
}

// backward answers the paths that file could have had before the maps of moves, walked from the
// last: a rename takes a path at or below its destination back to the same place at or below its
// source; an extract takes its destination at i>0 back to its source at i, and the file that
// receives the declarations both to itself and to a non-test file of its source package (member),
// where the declarations came from; a split takes a path below its destinations both to itself and
// to its shared file, which held the entry before the split.
func backward(file string, moves []move) []string {
	paths := []string{file}
	for j := len(moves) - 1; j >= 0; j-- {
		m := moves[j]
		var earlier []string
		for _, p := range paths {
			switch m.Kind {
			case "file_rename":
				back := p
				for i, destination := range m.Destinations {
					if rest, ok := under(p, destination); ok {
						back = m.Sources[i] + rest
						break
					}
				}
				earlier = append(earlier, back)
			case "go_decl_extract":
				back := []string{p}
				for i := 1; i < len(m.Destinations); i++ {
					if p == m.Destinations[i] {
						back = []string{m.Sources[i]}
					}
				}
				if p == m.Destinations[0] {
					back = append(back, m.Sources[0]+"/"+member)
				}
				earlier = append(earlier, back...)
			case "file_split":
				earlier = append(earlier, p)
				if slices.ContainsFunc(m.Destinations, func(dir string) bool { return strings.HasPrefix(p, dir+"/") }) {
					earlier = append(earlier, m.Sources[0])
				}
			}
		}
		paths = earlier
	}
	return paths
}

// Groups joins the paths that stand for one file: a path a list or seed line names, at the head or
// at the base, with each path the tree holds that the tree's maps take it to, so a line keyed by a
// moved file's old path counts for its new paths until a change writes the new path. Only a map
// records a move: a file that git alone renamed is a new file, and its old path's lines count for
// no file the tree holds.
type Groups struct {
	tree   Scope
	parent map[string]string
}

// Groups answers no joins yet over the tree.
func (s Scope) Groups() *Groups {
	return &Groups{tree: s, parent: map[string]string{}}
}

// Find answers the group of file, by one path of it.
func (g *Groups) Find(file string) string {
	root := file
	for g.parent[root] != "" && g.parent[root] != root {
		root = g.parent[root]
	}
	for file != root {
		next := g.parent[file]
		g.parent[file] = root
		file = next
	}
	return root
}

// Join puts a and b in one group.
func (g *Groups) Join(a, b string) {
	if ra, rb := g.Find(a), g.Find(b); ra != rb {
		g.parent[rb] = ra
	}
}

// follow joins key, a path a list or seed names, with each path the tree holds that the tree's
// maps take it to: from the start of the registry, and where the tree holds key, by the maps that
// keep their source alone.
func (g *Groups) follow(counts ...map[string]int) {
	for _, each := range counts {
		for key := range each {
			for p := range g.tree.replay(key, g.tree.maps, g.tree.files[key]) {
				if g.tree.files[p] {
					g.Join(key, p)
				}
			}
		}
	}
}

// sum answers counts by group.
func (g *Groups) sum(counts map[string]int) map[string]int {
	out := map[string]int{}
	for key, count := range counts {
		out[g.Find(key)] += count
	}
	return out
}

// named answers, for each group of the keys of firsts, its first key in path order, by which
// findings name the group, and that key's value in firsts, the number of its first line.
func (g *Groups) named(firsts map[string]int) (map[string]string, map[string]int) {
	named, first := map[string]string{}, map[string]int{}
	for _, key := range slices.Sorted(maps.Keys(firsts)) {
		if group := g.Find(key); named[group] == "" {
			named[group], first[group] = key, firsts[key]
		}
	}
	return named, first
}
