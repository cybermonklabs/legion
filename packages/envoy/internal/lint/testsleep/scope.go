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
// of RegistryDir records, needs no change here or in the list: a file a map took from a file the
// rule reads is read wherever the map put it (Scope.Reads), and a list line follows a file through
// the maps (Groups).
var (
	// serverTree is the Dispatch server tree, relative to the repository root, where the rule
	// reads test helper packages' non-test files too: the trees of packages/envoy, and dispatch,
	// where the server's code goes in the root module.
	serverTree = []string{"packages/envoy/internal/dispatch", "packages/envoy/cmd/dispatch", "dispatch"}

	// HelperPackages names each package of the Dispatch server tree whose non-test files are test
	// helpers although no element of its import path ends in "test", by its directory relative to
	// the repository root, with the reason: the rule reads its non-test files as it reads a test
	// file, wherever a move takes them. A package that a non-test file of a package outside the
	// tests imports stays out, as testlimits (store/cmd/connections), answerswindow
	// (cmd/dispatch-seed) and legionfacts/independent (its cmd, run against production) do.
	HelperPackages = map[string]string{
		"packages/envoy/internal/dispatch/benchtime":             "the harness that times the server's statements in its tests: a test helper, since only test files import it",
		"packages/envoy/internal/dispatch/delivery/deliveryseed": "the delivery history a test writes: a test helper, since only test files and deliverytest import it",
		"packages/envoy/internal/dispatch/pmdoc/heavybodies":     "the heavy document bodies that the reader's and the API's tests write: a test helper, since only test files import it",
	}
)

// member is the base name of a non-test file of a directory that the rule judges by the directory
// alone: a name no file holds, which no path rule but the directory's own reads.
const member = "\x00.go"

// Scope is one tree as the rule reads it: its .go and go.mod files, each by its path relative to
// the tree's root with slashes; the Go modules its go.work uses, each by its directory ("." for
// the root module, which counts once go.work names it) with its line; and the maps of RegistryDir,
// in the order main's first-parent history applies them. It remembers each file it judged
// (Reads).
type Scope struct {
	root    string
	files   map[string]bool
	sorted  []string
	modules map[string]int
	maps    []move
	read    map[string]bool
	asking  map[string]bool
	held    map[string]bool
}

// move is one map of RegistryDir, as far as the rule follows it: its id, kind, sources and
// destinations, and the path of its manifest, relative to the repository root, which findings name.
type move struct {
	ID           string   `json:"id"`
	Kind         string   `json:"kind"`
	Sources      []string `json:"sources"`
	Destinations []string `json:"destinations"`
	manifest     string
}

// ReadScope reads the tree whose root is root: its .go and go.mod files (a walk that skips .git and
// node_modules), go.work's use directives, and each map of RegistryDir in the order order gives
// their ids, the order main's first-parent history adds them (tools/moves/README.md, "The map"). A
// go.work it cannot read, a map it cannot read, of a kind it does not follow or whose id order does
// not hold, are errors.
func ReadScope(root string, order []string) (Scope, error) {
	files := map[string]bool{}
	err := filepath.WalkDir(root, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if name != root && (entry.Name() == ".git" || entry.Name() == "node_modules") {
				return filepath.SkipDir
			}
			return nil
		}
		if relative, err := filepath.Rel(root, name); err != nil {
			return err
		} else if tracked(relative) {
			files[filepath.ToSlash(relative)] = true
		}
		return nil
	})
	if err != nil {
		return Scope{}, err
	}
	return newScope(root, files, order)
}

// ReadBaseScope reads a base: its files are paths, one a line as git ls-tree -r --name-only prints
// them, and dir holds the base's go.work and the manifests of its registry; order is ReadScope's.
func ReadBaseScope(dir, paths string, order []string) (Scope, error) {
	files := map[string]bool{}
	for line := range strings.SplitSeq(paths, "\n") {
		if line != "" && tracked(line) {
			files[line] = true
		}
	}
	return newScope(dir, files, order)
}

// tracked is whether the rule keeps the path of file in a Scope: a .go file or a go.mod file.
func tracked(file string) bool {
	return strings.HasSuffix(file, ".go") || path.Base(filepath.ToSlash(file)) == "go.mod"
}

func newScope(root string, files map[string]bool, order []string) (Scope, error) {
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
	byID := map[string]move{}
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
		byID[path.Base(path.Dir(each.manifest))] = each
	}
	var moves []move
	for _, id := range order {
		if each, ok := byID[id]; ok {
			moves = append(moves, each)
			delete(byID, id)
		}
	}
	if len(byID) > 0 {
		return Scope{}, fmt.Errorf("main's first-parent history gives no order to the maps %s, so their order among the moves is unknown", strings.Join(slices.Sorted(maps.Keys(byID)), ", "))
	}
	return Scope{root: root, files: files, sorted: slices.Sorted(maps.Keys(files)), modules: modules, maps: moves, read: map[string]bool{}, asking: map[string]bool{}, held: map[string]bool{}}, nil
}

// RegistryIDs answers the ids of the maps of RegistryDir that the tree at root holds, each the name
// of a directory that holds a manifest.json.
func RegistryIDs(root string) ([]string, error) {
	manifests, err := filepath.Glob(filepath.Join(root, filepath.FromSlash(RegistryDir), "*", "manifest.json"))
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, manifest := range manifests {
		ids = append(ids, filepath.Base(filepath.Dir(manifest)))
	}
	return ids, nil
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

// Reads is whether the rule reads the file at file (relative to the repository root) in this tree:
// a file it can read where it is (eligible), of the class the rule reads (class).
func (s Scope) Reads(file string) bool {
	return s.eligible(file) && s.class(file)
}

// class is whether file is of the class the rule reads, by its path (pathClass), or because a map
// of the tree's registry put it where it is from a file of that class, which the rule judges the
// same way, back through every map, wherever the earlier path was: a class travels with the file. A
// rename takes each path at or below its source to the same place at or below its destination; a
// split takes its shared file to each file under its destinations; a declaration extract takes
// each test file it names to its own destination, and the non-test files of its source package to
// the file that receives the declarations, so that file is of the class when the package held a
// non-test file of it then (packageHeldHelper). The tree keeps no record of a rename git alone
// made, so a git rename gives no class.
func (s Scope) class(file string) bool {
	if known, ok := s.read[file]; ok {
		return known
	}
	if s.asking[file] {
		return false
	}
	s.asking[file] = true
	class := s.pathClass(file) || s.classByMaps(file)
	delete(s.asking, file)
	s.read[file] = class
	return class
}

func (s Scope) classByMaps(file string) bool {
	for index, m := range s.maps {
		switch m.Kind {
		case "file_rename":
			for i, destination := range m.Destinations {
				if rest, ok := under(file, destination); ok && s.class(m.Sources[i]+rest) {
					return true
				}
			}
		case "file_split":
			for _, destination := range m.Destinations {
				if _, ok := under(file, destination); ok && s.class(m.Sources[0]) {
					return true
				}
			}
		case "go_decl_extract":
			for i := 1; i < len(m.Sources); i++ {
				if file == m.Destinations[i] && s.class(m.Sources[i]) {
					return true
				}
			}
			if file == m.Destinations[0] && s.packageHeldHelper(m.Sources[0], index) {
				return true
			}
		}
	}
	return false
}

// packageHeldHelper is whether the package of the directory dir held a non-test file of the class
// when the map at index took declarations out of it: a file the directory's own path gives the
// class, a non-test file an earlier map put directly in it, or a non-test file of the tree still
// directly in it. Test files do not count: nearly every package holds one, and a declaration moves
// from a non-test file.
func (s Scope) packageHeldHelper(dir string, index int) bool {
	key := fmt.Sprintf("%d %s", index, dir)
	if known, ok := s.held[key]; ok {
		return known
	}
	s.held[key] = false
	held := s.class(dir + "/" + member)
	for _, m := range s.maps[:index] {
		if held {
			break
		}
		for i, destination := range m.Destinations {
			switch {
			case m.Kind == "file_rename" && destination == dir:
				held = s.class(m.Sources[i] + "/" + member)
			case m.Kind == "file_rename" && path.Dir(destination) == dir && strings.HasSuffix(destination, ".go") && !strings.HasSuffix(destination, "_test.go"):
				held = s.class(destination)
			case m.Kind == "file_split" && destination == dir:
				held = s.class(m.Sources[0])
			case m.Kind == "go_decl_extract" && i == 0 && path.Dir(destination) == dir:
				held = s.class(destination)
			}
			if held {
				break
			}
		}
	}
	for _, file := range s.sorted {
		if held {
			break
		}
		held = path.Dir(file) == dir && strings.HasSuffix(file, ".go") && !strings.HasSuffix(file, "_test.go") && s.class(file)
	}
	s.held[key] = held
	return held
}

// eligible is whether a file at file is one the rule can read where it is: a .go file of a module
// go.work uses, below no directory Census skips (testdata, node_modules, a name that starts with
// . or _, or one that holds a module of its own).
func (s Scope) eligible(file string) bool {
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
			if s.files[path.Join(module, strings.Join(elements[:i+1], "/"), "go.mod")] {
				return false
			}
		}
	}
	return true
}

// pathClass is whether the path of file alone makes it a file the rule reads, wherever that path
// is: a _test.go file, or a non-test .go file of a package HelperPackages names, or of one of the
// Dispatch server tree with an element, within its module, that ends in "test" (store/storetest,
// horizontest).
func (s Scope) pathClass(file string) bool {
	base := path.Base(file)
	if !strings.HasSuffix(base, ".go") || strings.HasPrefix(base, ".") || strings.HasPrefix(base, "_") {
		return false
	}
	if strings.HasSuffix(base, "_test.go") {
		return true
	}
	dir := path.Dir(file)
	if _, named := HelperPackages[dir]; named {
		return true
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

// ReadFiles answers each .go file of the tree the rule reads (Reads), in path order.
func (s Scope) ReadFiles() []string {
	var out []string
	for _, file := range s.sorted {
		if strings.HasSuffix(file, ".go") && s.Reads(file) {
			out = append(out, file)
		}
	}
	return out
}

// Census parses each file of files that the tree's root holds (relative to it), and answers each
// one that holds a real-clock sleep, with its sleeps in the order they are written, and each
// module's directory with the count of the test files of files the rule reads there. A file it
// cannot parse is an error that names it.
func (s Scope) Census(files []string) (map[string][]Sleep, map[string]int, error) {
	census, tests := map[string][]Sleep{}, map[string]int{}
	for _, file := range files {
		name := filepath.Join(s.root, filepath.FromSlash(file))
		if _, err := os.Stat(name); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if strings.HasSuffix(file, "_test.go") && s.Reads(file) {
			tests[s.moduleOf(file)]++
		}
		found, err := s.sleepsOf(file)
		if err != nil {
			return nil, nil, err
		}
		if len(found) > 0 {
			census[file] = found
		}
	}
	return census, tests, nil
}

// sleepsOf parses the file at file (relative to the tree's root) and answers its real-clock sleeps.
func (s Scope) sleepsOf(file string) ([]Sleep, error) {
	return parseSleeps(filepath.Join(s.root, filepath.FromSlash(file)), nil)
}

// SleepsIn parses src, the content of the file named file, and answers its real-clock sleeps.
func SleepsIn(file string, src []byte) ([]Sleep, error) {
	return parseSleeps(file, src)
}

// parseSleeps parses the file named name, read from src unless src is nil, and answers its
// real-clock sleeps.
func parseSleeps(name string, src any) ([]Sleep, error) {
	fset := token.NewFileSet()
	parsed, err := parser.ParseFile(fset, name, src, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	var out []Sleep
	for _, each := range sleeps(parsed, imported(parsed)) {
		position := fset.PositionFor(each.at, false)
		each.Line, each.Column = position.Line, position.Column
		out = append(out, each.Sleep)
	}
	return out, nil
}

// Coverage judges the rule's reach: go.work uses each of requiredModules, each module it uses gave
// the rule at least one test file, as tests (Census) counts them, and, where data is not "", the
// directory of a Bazel test's data, each module's go.mod is there, since a target runs again only
// for a change to its data. Each finding names the module root, at its line of go.work.
func (s Scope) Coverage(tests map[string]int, data string) []string {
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
	return findings
}
