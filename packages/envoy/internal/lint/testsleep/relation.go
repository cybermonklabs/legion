package testsleep

import (
	"cmp"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
)

// The relation from the base to the head is composed per file: a file's paths are replayed
// through each map in apply order (replay), on paths each stage has, not the head's, and only the
// paths the replay ends on are looked up at the head. git's rename between the base and the head
// adds one more edge from the base path to its head path: git flattens the maps it sees, and it
// sees a move a map does not record.

// replay answers the paths that the maps of moves, in order, take start to, each with the
// manifest of the map that put it there ("" for start where no map moved it). A rename moves each
// path at or below a source to the same place at or below its destination; a declaration extract
// moves each test file it names to its own destination, and adds the file that receives the
// declarations for each non-test file of its source package, which stays; a split adds each .go
// file of the head (s) under its destinations, and its shared file stays. Where held, start is a
// file the head still holds, which a rename or an extract that would move start itself does not
// move: such a path names the file the head holds, and a map that kept its source still applies.
func (s Scope) replay(start string, moves []move, held bool) map[string]string {
	return s.replayStages(start, moves, held, nil)
}

// replayStages is replay that hands before, where not nil, each map's index and the paths the
// replay holds just before that map.
func (s Scope) replayStages(start string, moves []move, held bool, before func(int, map[string]string)) map[string]string {
	at := map[string]string{start: ""}
	for index, m := range moves {
		if before != nil {
			before(index, at)
		}
		next := map[string]string{}
		for p, via := range at {
			stays := held && p == start
			switch m.Kind {
			case "file_rename":
				moved := false
				for i, source := range m.Sources {
					if rest, ok := under(p, source); ok && !stays {
						next[m.Destinations[i]+rest], moved = m.manifest, true
						break
					}
				}
				if !moved {
					keep(next, p, via)
				}
			case "go_decl_extract":
				moved := false
				for i := 1; i < len(m.Sources); i++ {
					if p == m.Sources[i] && !stays {
						next[m.Destinations[i]], moved = m.manifest, true
					}
				}
				if !moved {
					keep(next, p, via)
				}
				if path.Dir(p) == m.Sources[0] && !strings.HasSuffix(p, "_test.go") {
					next[m.Destinations[0]] = m.manifest
				}
			case "file_split":
				keep(next, p, via)
				if p == m.Sources[0] {
					for _, piece := range s.splitPieces(m.Destinations, moves[index+1:]) {
						next[piece] = m.manifest
					}
				}
			}
		}
		at = next
	}
	return at
}

// keep puts p in next with via, unless a map already put it there.
func keep(next map[string]string, p, via string) {
	if _, ok := next[p]; !ok {
		next[p] = via
	}
}

// splitPieces answers the paths a split whose destinations are dests put files at, as the split's
// own step has them: each .go file of the head walked back through later, the maps after the split
// (backward), at each path at or below a destination it reaches. The maps after the split then
// carry each piece forward to where the head holds it.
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

// Since is the part of the relation that one change adds: the base's tree, the maps the head's
// registry holds and the base's does not, in apply order, and the renames git reports between the
// base and the head (ParseRenames).
type Since struct {
	Base    Scope
	Maps    []move
	Renames map[string]string
}

// SinceBase answers the maps of head's registry that base's does not hold, in head's apply order,
// with base and renames.
func SinceBase(head, base Scope, renames map[string]string) Since {
	held := map[string]bool{}
	for _, m := range base.maps {
		held[m.manifest] = true
	}
	var added []move
	for _, m := range head.maps {
		if !held[m.manifest] {
			added = append(added, m)
		}
	}
	return Since{Base: base, Maps: added, Renames: renames}
}

// Carry is the relation from the base to the head over the files the rule read at the base.
type Carry struct {
	// To is each file the rule read at the base with each path the head holds that the relation
	// takes it to, and what put it there: "" where no move did, "the rename git reports", or the
	// manifest of a map.
	To map[string]map[string]string
	// Lost is each file the rule read at the base that the relation takes to no path the head
	// holds, in path order: deleted, or moved by nothing the relation records.
	Lost []string
	// Missing is each destination of a map since the base that the relation takes a file of To
	// to, which the head does not hold and no later map moves on: it reads as a file the rule
	// read, deleted there.
	Missing []Missing
	// Untraced is each file of the head that no file of the base traces to, at a path the base does
	// not hold or where a map since the base put it, that the head does not read and that holds a
	// real-clock sleep, with that map's manifest ("" where no map put it). It is filled only where
	// Lost or Missing holds a file.
	Untraced map[string]string
	base     Scope
}

// Missing is a destination of a map since the base, with the map's manifest and the file of the
// base the relation takes there.
type Missing struct {
	Destination, Manifest, File string
}

// baseAllows is whether allowed, the base list's allowance by its keys, allows sleeps to the base
// file at file: a key that is the file, or a key the base's own maps take to it, as a line keyed by
// an old path counts for where the maps moved its file.
func (carry Carry) baseAllows(allowed map[string]int, file string) bool {
	for key, count := range allowed {
		if count == 0 {
			continue
		}
		if key == file {
			return true
		}
		if _, reached := carry.base.replay(key, carry.base.maps, carry.base.files[key])[file]; reached {
			return true
		}
	}
	return false
}

// renamedByGit is what a Carry names where git's rename put a file.
const renamedByGit = "the rename git reports"

// CarryFrom composes the relation from since's base to the head (s): each file of the base, replayed
// through since's maps, and its git rename. It answers each file the rule read at the base with the
// paths the head holds that it reaches; the files it read that reach none; for each file it read
// that reaches some, each destination of a map on its way that the head does not hold and no later
// map moves on (a path a rename or an extract put it at, or a split's destination directory that
// holds no entry a file of the head walks back to); and, where it lost a file or a destination,
// each file Untraced holds. A file it cannot parse is an error.
func (s Scope) CarryFrom(since Since) (Carry, error) {
	carry := Carry{To: map[string]map[string]string{}, Untraced: map[string]string{}, base: since.Base}
	reached := map[string]bool{}
	for _, file := range since.Base.sorted {
		if !strings.HasSuffix(file, ".go") {
			continue
		}
		read := since.Base.Reads(file)
		var missing []Missing
		var emptied func(int, map[string]string)
		if read {
			emptied = func(index int, at map[string]string) {
				m := since.Maps[index]
				if _, ok := at[m.Sources[0]]; m.Kind != "file_split" || !ok {
					return
				}
				pieces := s.splitPieces(m.Destinations, since.Maps[index+1:])
				for _, destination := range m.Destinations {
					if !slices.ContainsFunc(pieces, func(p string) bool { return strings.HasPrefix(p, destination+"/") }) {
						missing = append(missing, Missing{Destination: destination, Manifest: m.manifest, File: file})
					}
				}
			}
		}
		to := map[string]string{}
		for p, via := range s.replayStages(file, since.Maps, false, emptied) {
			switch {
			case s.files[p]:
				to[p] = via
			case read && via != "":
				missing = append(missing, Missing{Destination: p, Manifest: via, File: file})
			}
		}
		if renamed, ok := since.Renames[file]; ok && s.files[renamed] {
			if _, already := to[renamed]; !already {
				to[renamed] = renamedByGit
			}
		}
		for p := range to {
			reached[p] = true
		}
		if !read {
			continue
		}
		if len(to) == 0 {
			carry.Lost = append(carry.Lost, file)
			continue
		}
		carry.To[file] = to
		carry.Missing = append(carry.Missing, missing...)
	}
	slices.SortFunc(carry.Missing, func(a, b Missing) int {
		return cmp.Or(strings.Compare(a.Destination, b.Destination), strings.Compare(a.Manifest, b.Manifest), strings.Compare(a.File, b.File))
	})
	if len(carry.Lost) == 0 && len(carry.Missing) == 0 {
		return carry, nil
	}
	for _, file := range s.sorted {
		if reached[file] || !strings.HasSuffix(file, ".go") || s.Reads(file) {
			continue
		}
		via := mapOf(file, since.Maps)
		if via == "" && since.Base.files[file] {
			continue
		}
		found, err := s.sleepsOf(file)
		if err != nil {
			return Carry{}, err
		}
		if len(found) > 0 {
			carry.Untraced[file] = via
		}
	}
	return carry, nil
}

// mapOf answers the manifest of the latest map of moves that put file where it is, by moving it there
// or adding it (backward, one map at a time), or "" where none did.
func mapOf(file string, moves []move) string {
	for j := len(moves) - 1; j >= 0; j-- {
		if earlier := backward(file, moves[j:j+1]); len(earlier) != 1 || earlier[0] != file {
			return moves[j].manifest
		}
	}
	return ""
}

// Unread answers a finding at each path the relation takes a file the rule read at the base to,
// which the head (s) does not read: the move took a sleep out of the rule. Each finding starts with
// that path, names the file and the move, and says how to keep it read.
func (s Scope) Unread(carry Carry) []string {
	var findings []string
	for _, file := range slices.Sorted(maps.Keys(carry.To)) {
		for _, to := range slices.Sorted(maps.Keys(carry.To[file])) {
			if s.Reads(to) {
				continue
			}
			by := carry.To[file][to]
			switch by {
			case "":
				by = "the change"
			case renamedByGit:
			default:
				by = "the map " + by
			}
			findings = append(findings, fmt.Sprintf("%s:1: testsleep: %s, which the rule read at the base, is where %s put it, and the rule does not read %s: a helper's directory needs an element that ends in \"test\" or a line of HelperPackages (a map in %s also keeps it read), and a test stays a _test.go file of a module of %s below no testdata, ignored directory or module of its own", to, file, by, to, RegistryDir, WorkPath))
		}
	}
	return findings
}

// Carried answers each path the relation takes a file the rule read at the base to, in path order,
// which Census counts beside the files the head reads, so a sleep the change took out of the rule
// is counted where it is.
func (carry Carry) Carried() []string {
	seen := map[string]bool{}
	for _, to := range carry.To {
		for p := range to {
			seen[p] = true
		}
	}
	return slices.Sorted(maps.Keys(seen))
}

// Groups joins the paths that stand for one file: a path a list or seed line names with each path
// the relation takes it to, so a line keyed by a moved file's old path counts for its new paths
// until a change writes the new path. A key of the head follows the head's registry alone, a
// record the tree keeps for every later change; a key of the base follows the relation since the
// base, git's renames included, so a list line that a git rename moves must be renamed with it.
type Groups struct {
	head   Scope
	since  *Since
	parent map[string]string
}

// Groups answers no joins yet over the tree; since is the change's part of the relation, nil for a
// run with no base.
func (s Scope) Groups(since *Since) *Groups {
	return &Groups{head: s, since: since, parent: map[string]string{}}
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

// followHead joins key, a path the head's list or seed names, with each path the head holds that
// the head's maps take it to: from the start of the registry, and where the head holds key, by the
// maps that keep their source alone.
func (g *Groups) followHead(counts ...map[string]int) {
	for _, each := range counts {
		for key := range each {
			for p := range g.head.replay(key, g.head.maps, g.head.files[key]) {
				if g.head.files[p] {
					g.Join(key, p)
				}
			}
		}
	}
}

// followBase joins key, a path the base's list, seed or census names, with each path the head
// holds that the relation takes it to: a file of the base through the maps since the base and its
// git rename, an older path through every map of the head's registry. With no base it follows the
// head's registry.
func (g *Groups) followBase(counts ...map[string]int) {
	if g.since == nil {
		g.followHead(counts...)
		return
	}
	for _, each := range counts {
		for key := range each {
			moves := g.head.maps
			if g.since.Base.files[key] {
				moves = g.since.Maps
			}
			for p := range g.head.replay(key, moves, false) {
				if g.head.files[p] {
					g.Join(key, p)
				}
			}
			if renamed, ok := g.since.Renames[key]; ok {
				g.Join(key, renamed)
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
