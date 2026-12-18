package testsleep

import (
	"encoding/json"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// WorkPath is go.work and RegistryDir the directory of the structural moves' maps
// (tools/moves/README.md), each relative to the repository root.
const (
	WorkPath    = "go.work"
	RegistryDir = "tools/moves/registry"
)

// requiredModules are the module roots go.work must keep using: the four whose tests the rule was
// widened to, so that a go.work that dropped one would leave its tests unread.
var requiredModules = []string{"packages/daemon", "packages/envoy", "packages/envoy/infra", "tools"}

// The rule's scope is go.work's modules (Scope), the Dispatch server tree below, the helper
// packages below and the moves of RegistryDir. A move of the Dispatch server's files, which a map
// of RegistryDir records, needs no change here or in the list: Scope.carried follows each moved
// file, and a file a move took from a test helper stays a helper's wherever the move put it
// (helperFile).
var (
	// serverTree is the Dispatch server tree, relative to the repository root, where the rule
	// reads test helper packages' non-test files too: the trees of packages/envoy, and dispatch,
	// where the server's code goes in the root module.
	serverTree = []string{"packages/envoy/internal/dispatch", "packages/envoy/cmd/dispatch", "dispatch"}

	// HelperPackages names each package of the Dispatch server tree whose non-test files are test
	// helpers although no element of its import path ends in "test", by its directory relative to
	// the repository root, with the reason: the rule reads its non-test files as it reads a test
	// file, wherever a move takes them.
	HelperPackages = map[string]string{
		"packages/envoy/internal/dispatch/benchtime":         "the harness that times the server's statements in its tests: a test helper, since only test files import it",
		"packages/envoy/internal/dispatch/pmdoc/heavybodies": "the heavy document bodies that the reader's and the API's tests write: a test helper, since only test files import it",
	}
)

// Scope is what the rule reads in one tree: the Go modules go.work uses, each by its directory
// relative to the tree's root ("." for the root module, which counts once go.work names it), and
// the moves of RegistryDir.
type Scope struct {
	root    string
	modules map[string]int
	moves   []move
}

// move is one map of RegistryDir, as far as the rule follows it: its kind, and its sources and
// destinations, and the path of its manifest, relative to the repository root, which findings name.
type move struct {
	ID           string   `json:"id"`
	Kind         string   `json:"kind"`
	Sources      []string `json:"sources"`
	Destinations []string `json:"destinations"`
	manifest     string
}

// ReadScope reads the scope of the tree whose root is root: go.work's use directives, and each
// map of RegistryDir, in its ID's order. A go.work it cannot read, and a map it cannot read or of a
// kind it does not follow, are errors.
func ReadScope(root string) (Scope, error) {
	work, err := os.ReadFile(filepath.Join(root, WorkPath))
	if err != nil {
		return Scope{}, err
	}
	modules, err := parseWork(string(work))
	if err != nil {
		return Scope{}, err
	}
	manifests, err := filepath.Glob(filepath.Join(root, filepath.FromSlash(RegistryDir), "*", "manifest.json"))
	if err != nil {
		return Scope{}, err
	}
	slices.Sort(manifests)
	var moves []move
	for _, manifest := range manifests {
		content, err := os.ReadFile(manifest)
		if err != nil {
			return Scope{}, err
		}
		var each move
		if err := json.Unmarshal(content, &each); err != nil {
			return Scope{}, fmt.Errorf("%s: %w", manifest, err)
		}
		switch each.Kind {
		case "file_rename", "file_split", "go_decl_extract":
		default:
			return Scope{}, fmt.Errorf("%s: the map's kind %q is none that the rule follows", manifest, each.Kind)
		}
		if len(each.Sources) == 0 || len(each.Sources) != len(each.Destinations) && each.Kind != "file_split" {
			return Scope{}, fmt.Errorf("%s: the map pairs %d sources with %d destinations", manifest, len(each.Sources), len(each.Destinations))
		}
		relative, err := filepath.Rel(root, manifest)
		if err != nil {
			return Scope{}, err
		}
		each.manifest = filepath.ToSlash(relative)
		moves = append(moves, each)
	}
	return Scope{root: root, modules: modules, moves: moves}, nil
}

// parseWork reads the module directories of go.work's use directives, a single one or a block,
// each with its line.
func parseWork(work string) (map[string]int, error) {
	used := map[string]int{}
	inUse := false
	for index, raw := range strings.Split(work, "\n") {
		line, _, _ := strings.Cut(raw, "//")
		fields := strings.Fields(line)
		switch {
		case len(fields) == 0:
		case inUse && fields[0] == ")":
			inUse = false
		case inUse:
			used[path.Clean(fields[0])] = index + 1
		case fields[0] == "use" && len(fields) == 2 && fields[1] == "(":
			inUse = true
		case fields[0] == "use" && len(fields) == 2:
			used[path.Clean(fields[1])] = index + 1
		}
	}
	if inUse || len(used) == 0 {
		return nil, fmt.Errorf("%s holds no use directive this reader can read", WorkPath)
	}
	return used, nil
}

// Census reads each file the rule reads in the scope's tree, and answers each one that holds a
// real-clock sleep, by its path relative to the tree's root with slashes, with its sleeps in the
// order they are written, and each module's directory with the count of test files it read there;
// a directory the tree lacks counts none (Coverage judges that). It reads no file under a directory
// that holds a module of its own, under node_modules, or that go ignores. A file it cannot parse is
// an error that names it.
func (s Scope) Census() (map[string][]Sleep, map[string]int, error) {
	census, tests := map[string][]Sleep{}, map[string]int{}
	for _, dir := range slices.Sorted(maps.Keys(s.modules)) {
		top := filepath.Join(s.root, filepath.FromSlash(dir))
		if _, err := os.Stat(top); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		err := filepath.WalkDir(top, func(name string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			base := entry.Name()
			if entry.IsDir() {
				if name == top {
					return nil
				}
				if base == "testdata" || base == "node_modules" || strings.HasPrefix(base, ".") || strings.HasPrefix(base, "_") {
					return filepath.SkipDir
				}
				if _, err := os.Stat(filepath.Join(name, "go.mod")); err == nil {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(base, ".go") || strings.HasPrefix(base, ".") || strings.HasPrefix(base, "_") {
				return nil
			}
			relative, err := filepath.Rel(s.root, name)
			if err != nil {
				return err
			}
			test := strings.HasSuffix(base, "_test.go")
			if !test && !s.helperFile(filepath.ToSlash(relative), map[string]bool{}) {
				return nil
			}
			if test {
				tests[dir]++
			}
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			for _, each := range sleeps(file, imported(file)) {
				position := fset.PositionFor(each.at, false)
				each.Line, each.Column = position.Line, position.Column
				census[filepath.ToSlash(relative)] = append(census[filepath.ToSlash(relative)], each.Sleep)
			}
			return nil
		})
		if err != nil {
			return nil, nil, err
		}
	}
	return census, tests, nil
}

// helperFile is whether the non-test file at file (relative to the repository root) is a test
// helper's, which the rule reads as it reads a test file: a file of a helper directory
// (helperDir), or a file a move took from a helper's file, wherever the move put it and whatever
// its new path is named: a file_rename's destination, a file under a file_split's destinations,
// and the file a go_decl_extract put a helper package's declarations in. A move keeps a helper a
// helper, so its sleeps stay counted. seen holds each path already asked, so a chain of moves that
// comes back to a path asks it once.
func (s Scope) helperFile(file string, seen map[string]bool) bool {
	if seen["file "+file] {
		return false
	}
	seen["file "+file] = true
	if s.helperDir(path.Dir(file), seen) {
		return true
	}
	for _, m := range s.moves {
		switch m.Kind {
		case "file_rename":
			for i, destination := range m.Destinations {
				if rest, ok := under(file, destination); ok && s.helperFile(m.Sources[i]+rest, seen) {
					return true
				}
			}
		case "go_decl_extract":
			if file == m.Destinations[0] && s.helperDir(m.Sources[0], seen) {
				return true
			}
		case "file_split":
			for _, destination := range m.Destinations {
				if _, ok := under(file, destination); ok && s.helperFile(m.Sources[0], seen) {
					return true
				}
			}
		}
	}
	return false
}

// helperDir is whether the directory dir (relative to the repository root) is a test helper
// package's: one HelperPackages names, one of the Dispatch server tree with an element, within its
// module, that ends in "test" (store/storetest, horizontest), or one a file_rename took from a
// helper directory, wherever it put it. A move is followed before the tree is: a helper a move took
// out of the server tree stays a helper.
func (s Scope) helperDir(dir string, seen map[string]bool) bool {
	if seen["dir "+dir] {
		return false
	}
	seen["dir "+dir] = true
	if _, named := HelperPackages[dir]; named {
		return true
	}
	for _, m := range s.moves {
		if m.Kind != "file_rename" {
			continue
		}
		for i, destination := range m.Destinations {
			if rest, ok := under(dir, destination); ok && s.helperDir(m.Sources[i]+rest, seen) {
				return true
			}
		}
	}
	inTree := slices.ContainsFunc(serverTree, func(root string) bool {
		_, ok := under(dir, root)
		return ok
	})
	return inTree && slices.ContainsFunc(strings.Split(s.within(dir), "/"), func(element string) bool {
		return strings.HasSuffix(element, "test")
	})
}

// within answers the directory dir (relative to the repository root) relative to the directory of
// its module, "." for the module's own; dir itself where no module holds it or the root one does.
func (s Scope) within(dir string) string {
	switch module := s.moduleOf(dir + "/"); module {
	case "", ".":
		return dir
	case dir:
		return "."
	default:
		return strings.TrimPrefix(dir, module+"/")
	}
}

// covers is whether the rule reads a file at file (relative to the repository root), by its path
// and the tree's modules: a .go file, of a module go.work uses, below no directory Census skips
// (testdata, node_modules, a name that starts with . or _, one that holds a module of its own),
// that is a _test.go file or a helper's (helperFile).
func (s Scope) covers(file string) bool {
	base := path.Base(file)
	if !strings.HasSuffix(base, ".go") || strings.HasPrefix(base, ".") || strings.HasPrefix(base, "_") {
		return false
	}
	module := s.moduleOf(file)
	if module == "" {
		return false
	}
	if within := s.within(path.Dir(file)); within != "." {
		elements := strings.Split(within, "/")
		for i, element := range elements {
			if element == "testdata" || element == "node_modules" || strings.HasPrefix(element, ".") || strings.HasPrefix(element, "_") {
				return false
			}
			if s.exists(path.Join(module, strings.Join(elements[:i+1], "/"), "go.mod")) {
				return false
			}
		}
	}
	return strings.HasSuffix(base, "_test.go") || s.helperFile(file, map[string]bool{})
}

// under answers the part of p past prefix ("" for prefix itself, "/<rest>" below it), and whether p
// is prefix or below it.
func under(p, prefix string) (string, bool) {
	if p == prefix {
		return "", true
	}
	if strings.HasPrefix(p, prefix+"/") {
		return strings.TrimPrefix(p, prefix), true
	}
	return "", false
}

// moduleOf answers the directory of the module that holds the file at file (relative to the
// repository root): the longest module directory that prefixes it, or "." for the root module,
// or "" for none.
func (s Scope) moduleOf(file string) string {
	module := ""
	for dir := range s.modules {
		switch {
		case dir == ".":
			if module == "" {
				module = "."
			}
		case strings.HasPrefix(file, dir+"/") && (module == "" || module == "." || len(dir) > len(module)):
			module = dir
		}
	}
	return module
}

// Coverage judges the rule's reach: go.work uses each of requiredModules, each module it uses gave
// the rule at least one test file, as tests (Census) counts them, and, where data is not "", the
// directory of a Bazel test's data, each module's go.mod is there, since a target runs again only
// for a change to its data. Each such finding names the module root, at its line of go.work. And
// no move of RegistryDir takes a file the rule read out of its reach (movesCovered). A tree it
// cannot read is an error.
func (s Scope) Coverage(tests map[string]int, data string) ([]string, error) {
	var findings []string
	for _, dir := range requiredModules {
		if _, used := s.modules[dir]; !used {
			findings = append(findings, fmt.Sprintf("%s:1: testsleep: go.work uses no module root %s, whose tests the rule must read", WorkPath, dir))
		}
	}
	for _, dir := range slices.Sorted(maps.Keys(s.modules)) {
		at := fmt.Sprintf("%s:%d: testsleep: the module root %s", WorkPath, s.modules[dir], dir)
		if tests[dir] == 0 {
			findings = append(findings, at+" gave the rule no test file to read: the run's tree lacks its directory or its tests")
		}
		if data == "" {
			continue
		}
		if _, err := os.Stat(filepath.Join(data, filepath.FromSlash(dir), "go.mod")); err != nil {
			findings = append(findings, at+" is missing from the target's data, so a change to its tests would not run the target again")
		}
	}
	moved, err := s.movesCovered()
	return append(findings, moved...), err
}

// RenamesCovered judges the renames git reports between the change's base and its head, each old
// path to its new one (ParseRenames): a file the rule read at its old path is one it reads at its
// new, so that no rename takes a sleep out of the rule. A rename is no map of RegistryDir, which
// stays in the tree for every later change to follow: a helper renamed by git alone stays read only
// where its new path names it a helper, by an element that ends in "test" or a line of
// HelperPackages. Each finding names the new path.
func (s Scope) RenamesCovered(renames map[string]string) []string {
	var findings []string
	for _, old := range slices.Sorted(maps.Keys(renames)) {
		if renamed := renames[old]; s.covers(old) && !s.covers(renamed) {
			findings = append(findings, fmt.Sprintf("%s:1: testsleep: git reports %s, which the rule reads, renamed to %s, which it does not read, so the file's sleeps would leave the rule", renamed, old, renamed))
		}
	}
	return findings
}

// movesCovered judges each move of RegistryDir: a file the rule read at its source, a test file or
// a helper's, is one it reads where the move put it, so that no move takes a sleep out of the
// rule (into testdata, a directory go ignores, a module of its own or none). Each finding names
// the map's manifest.
func (s Scope) movesCovered() ([]string, error) {
	var findings []string
	for _, m := range s.moves {
		moved, err := s.movedFiles(m)
		if err != nil {
			return nil, err
		}
		for _, each := range moved {
			if each.read && !s.covers(each.to) {
				findings = append(findings, fmt.Sprintf("%s:1: testsleep: the move %s takes %s, which the rule reads, to %s, which it does not read", m.manifest, m.ID, each.from, each.to))
			}
		}
	}
	return findings, nil
}

// movedFile is a .go file of the tree a move put where it is (to), the path it came from (from),
// and whether the rule read it there (read).
type movedFile struct {
	from, to string
	read     bool
}

// movedFiles answers the .go files of the tree the move m put where they are: each file at or
// below a file_rename's destination, from the same place below its source; each file below a
// file_split's destinations, from its shared file; and a go_decl_extract's destinations, from the
// package (whose read is whether it is a helper's) and the test files it took.
func (s Scope) movedFiles(m move) ([]movedFile, error) {
	var out []movedFile
	switch m.Kind {
	case "file_rename":
		for i, destination := range m.Destinations {
			files, err := s.goFilesAt(destination)
			if err != nil {
				return nil, err
			}
			for _, file := range files {
				rest, _ := under(file, destination)
				out = append(out, movedFile{from: m.Sources[i] + rest, to: file, read: s.covers(m.Sources[i] + rest)})
			}
		}
	case "file_split":
		for _, destination := range m.Destinations {
			files, err := s.goFilesAt(destination)
			if err != nil {
				return nil, err
			}
			for _, file := range files {
				out = append(out, movedFile{from: m.Sources[0], to: file, read: s.covers(m.Sources[0])})
			}
		}
	case "go_decl_extract":
		for i, destination := range m.Destinations {
			if !s.exists(destination) {
				continue
			}
			read := i > 0 && s.covers(m.Sources[i]) || i == 0 && s.helperDir(m.Sources[0], map[string]bool{})
			out = append(out, movedFile{from: m.Sources[i], to: destination, read: read})
		}
	}
	return out, nil
}

// goFilesAt answers the .go files at at (relative to the repository root): at itself where it is a
// file, each file below it where it is a directory, and none where the tree holds neither.
func (s Scope) goFilesAt(at string) ([]string, error) {
	top := filepath.Join(s.root, filepath.FromSlash(at))
	if _, err := os.Stat(top); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	var out []string
	err := filepath.WalkDir(top, func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(name, ".go") {
			return err
		}
		relative, err := filepath.Rel(s.root, name)
		if err != nil {
			return err
		}
		out = append(out, filepath.ToSlash(relative))
		return nil
	})
	return out, err
}

// exists is whether the scope's tree holds a file at file.
func (s Scope) exists(file string) bool {
	_, err := os.Stat(filepath.Join(s.root, filepath.FromSlash(file)))
	return err == nil
}

// carried answers the paths of the tree that file, a path a list or seed line names, stands for
// across the moves: file itself while no move takes it, or while the move keeps it (a split's
// skeleton, a package a go_decl_extract map takes declarations from), and each path a move takes it
// to. A file_rename takes a source path, or a path under a source directory, that the tree no
// longer holds; a go_decl_extract takes a _test.go source the tree no longer holds to its
// destination, and a non-test file of its source package to the file that receives the
// declarations too; a file_split takes its shared file to every file of files under its
// destinations. files are the tree's files that hold sleeps.
func (s Scope) carried(file string, files []string) []string {
	var out []string
	seen := map[string]bool{}
	frontier := []string{file}
	for len(frontier) > 0 {
		at := frontier[0]
		frontier = frontier[1:]
		if seen[at] {
			continue
		}
		seen[at] = true
		to, keeps := s.moveOnce(at, files)
		if to == nil || keeps {
			out = append(out, at)
		}
		frontier = append(frontier, to...)
	}
	return out
}

// moveOnce answers where the moves take file in one step, and whether one keeps it where it is;
// nil when none takes it.
func (s Scope) moveOnce(file string, files []string) ([]string, bool) {
	var to []string
	keeps, took := true, false
	for _, m := range s.moves {
		switch m.Kind {
		case "file_rename":
			for i, source := range m.Sources {
				if (file == source || strings.HasPrefix(file, source+"/")) && !s.exists(file) {
					to, took, keeps = append(to, m.Destinations[i]+strings.TrimPrefix(file, source)), true, false
				}
			}
		case "go_decl_extract":
			for i := 1; i < len(m.Sources); i++ {
				if file == m.Sources[i] && !s.exists(file) {
					to, took, keeps = append(to, m.Destinations[i]), true, false
				}
			}
			if !strings.HasSuffix(file, "_test.go") && path.Dir(file) == m.Sources[0] {
				to, took = append(to, m.Destinations[0]), true
			}
		case "file_split":
			if file != m.Sources[0] {
				continue
			}
			took = true
			for _, entry := range files {
				if slices.ContainsFunc(m.Destinations, func(dir string) bool { return strings.HasPrefix(entry, dir+"/") }) {
					to = append(to, entry)
				}
			}
		}
	}
	if !took {
		return nil, false
	}
	return to, keeps
}

// Groups joins the paths that stand for one file: a path a list or seed line names with each path
// the moves carried it to (Scope.carried), and a base's path with the path git reports it renamed
// to. A line keyed by a moved file's old path counts for its new paths, until a change writes the
// new path into the list.
type Groups struct {
	scope  Scope
	files  []string
	parent map[string]string
}

// Groups answers no joins yet over census, the scope's tree's census.
func (s Scope) Groups(census map[string][]Sleep) *Groups {
	return &Groups{scope: s, files: slices.Sorted(maps.Keys(census)), parent: map[string]string{}}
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

// Follow joins key, a path a list or seed line names, with each path of the tree it stands for.
func (g *Groups) Follow(key string) {
	for _, file := range g.scope.carried(key, g.files) {
		g.Join(key, file)
	}
}

// follow joins each key of each of counts with the paths it stands for (Follow); a comparison
// follows all its keys before it sums any, so that each sum sees every join.
func (g *Groups) follow(counts ...map[string]int) {
	for _, each := range counts {
		for key := range each {
			g.Follow(key)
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
