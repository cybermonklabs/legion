package testsleep

import (
	"maps"
	"path"
	"slices"
	"strings"
)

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
					for _, piece := range s.splitPieces(m, moves[index+1:]) {
						next[piece] = true
					}
				}
			}
		}
		at = next
	}
	return at
}

func (s Scope) splitPieces(m move, later []move) []string {
	pieces := map[string]bool{}
	for _, file := range s.sorted {
		if !strings.HasSuffix(file, ".go") {
			continue
		}
		for _, p := range backward(file, later) {
			if pieceOf(m, p) {
				pieces[p] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(pieces))
}

func pieceOf(m move, p string) bool {
	return p != m.Sources[0] && slices.ContainsFunc(m.Destinations, func(pattern string) bool { return selects(pattern, p) })
}

func selects(pattern, p string) bool {
	if !strings.ContainsAny(pattern, "*?[") {
		_, ok := under(p, pattern)
		return ok
	}
	return segmentsMatch(strings.Split(pattern, "/"), strings.Split(p, "/"))
}

func segmentsMatch(pattern, p []string) bool {
	for len(pattern) > 0 {
		if pattern[0] == "**" {
			if len(pattern) == 1 {
				return len(p) > 0
			}
			for skip := 0; skip <= len(p); skip++ {
				if segmentsMatch(pattern[1:], p[skip:]) {
					return true
				}
			}
			return false
		}
		if len(p) == 0 {
			return false
		}
		if ok, err := path.Match(pattern[0], p[0]); err != nil || !ok {
			return false
		}
		pattern, p = pattern[1:], p[1:]
	}
	return len(p) == 0
}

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
				if pieceOf(m, p) {
					earlier = append(earlier, m.Sources[0])
				}
			}
		}
		paths = earlier
	}
	return paths
}

type Groups struct {
	tree    Scope
	parent  map[string]string
	present map[string]bool
}

func (s Scope) Groups() *Groups {
	return &Groups{tree: s, parent: map[string]string{}, present: map[string]bool{}}
}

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

func (g *Groups) Join(a, b string) {
	if ra, rb := g.Find(a), g.Find(b); ra != rb {
		g.parent[rb] = ra
	}
}

func (g *Groups) follow(counts ...map[string]int) {
	for _, each := range counts {
		for key := range each {
			if g.tree.files[key] {
				g.present[key] = true
			}
			for p := range g.tree.replay(key, g.tree.maps, g.tree.files[key]) {
				if g.tree.files[p] {
					g.Join(key, p)
					g.present[p] = true
				}
			}
		}
	}
}

func (g *Groups) holds(group string) bool {
	for p := range g.present {
		if g.Find(p) == group {
			return true
		}
	}
	return false
}

func (g *Groups) sum(counts map[string]int) map[string]int {
	out := map[string]int{}
	for key, count := range counts {
		out[g.Find(key)] += count
	}
	return out
}

func (g *Groups) firstLines(lines map[string]Line) map[string]Line {
	out := map[string]Line{}
	for _, key := range slices.Sorted(maps.Keys(lines)) {
		if group := g.Find(key); out[group].File == "" {
			out[group] = lines[key]
		}
	}
	return out
}
