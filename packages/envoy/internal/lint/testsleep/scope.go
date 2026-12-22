package testsleep

import (
	"encoding/json"
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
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

// The rule's scope is go.work's modules (Scope), the Dispatch server tree below and the helper
// packages below. A list line follows its file through the moves of RegistryDir since a change's
// base (WithMoves, Groups), so a change that records a move renames the lines of each file it
// moves, and the list's comparison with the base's joins the two names.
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
// the root module, which counts once go.work names it) with its line; and the maps of RegistryDir
// that a list line follows, in the order they apply (WithMoves).
type Scope struct {
	root    string
	files   map[string]bool
	sorted  []string
	modules map[string]int
	maps    []move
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
// node_modules) and go.work's use directives. It follows no map (WithMoves). A go.work it cannot
// read is an error.
func ReadScope(root string) (Scope, error) {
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
	return newScope(root, files)
}

// tracked is whether the rule keeps the path of file in a Scope: a .go file or a go.mod file.
func tracked(file string) bool {
	return strings.HasSuffix(file, ".go") || path.Base(filepath.ToSlash(file)) == "go.mod"
}

func newScope(root string, files map[string]bool) (Scope, error) {
	work, err := os.ReadFile(filepath.Join(root, WorkPath))
	if err != nil {
		return Scope{}, err
	}
	modules, err := parseWork(string(work))
	if err != nil {
		return Scope{}, err
	}
	return Scope{root: root, files: files, sorted: slices.Sorted(maps.Keys(files)), modules: modules}, nil
}

// WithMoves answers the scope following the maps of RegistryDir that moves holds, in the order they
// apply: a JSON array of their manifests, as moves.bzl writes the maps since a change's base in the
// order main's first-parent history applies them. A list line follows its file through them
// (Groups). A map of a kind the rule does not follow, or whose sources and destinations do not
// pair, is an error.
func (s Scope) WithMoves(moves string) (Scope, error) {
	if err := json.Unmarshal([]byte(moves), &s.maps); err != nil {
		return s, fmt.Errorf("the maps since the base: %w", err)
	}
	for i, each := range s.maps {
		each.manifest = path.Join(RegistryDir, each.ID, "manifest.json")
		switch each.Kind {
		case "file_rename", "file_split", "go_decl_extract":
		default:
			return s, fmt.Errorf("%s: the map's kind %q is none that the rule follows", each.manifest, each.Kind)
		}
		if len(each.Sources) == 0 || len(each.Sources) != len(each.Destinations) && each.Kind != "file_split" {
			return s, fmt.Errorf("%s: the map pairs %d sources with %d destinations", each.manifest, len(each.Sources), len(each.Destinations))
		}
		s.maps[i] = each
	}
	return s, nil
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
// a file it can read where it is (eligible), of the class the rule reads by its path (pathClass).
// No map gives a class: a moved helper is one by its new path, or by a line of HelperPackages.
func (s Scope) Reads(file string) bool {
	return s.eligible(file) && s.pathClass(file)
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

// Census parses each file of files, relative to the tree's root, and answers each one that holds a
// real-clock sleep, with its sleeps in the order they are written, and each module's directory
// with the count of the test files of files the rule reads there. It parses on every processor:
// the four modules hold some ten thousand test files, and the Bazel test that reads them is small.
// A file it cannot parse is an error that names it.
func (s Scope) Census(files []string) (map[string][]Sleep, map[string]int, error) {
	found := make([][]Sleep, len(files))
	failed := make([]error, len(files))
	var next atomic.Int64
	var workers sync.WaitGroup
	for range runtime.GOMAXPROCS(0) {
		workers.Go(func() {
			for i := int(next.Add(1) - 1); i < len(files); i = int(next.Add(1) - 1) {
				found[i], failed[i] = s.sleepsOf(files[i])
			}
		})
	}
	workers.Wait()
	census, tests := map[string][]Sleep{}, map[string]int{}
	for i, file := range files {
		if failed[i] != nil {
			return nil, nil, failed[i]
		}
		if strings.HasSuffix(file, "_test.go") && s.Reads(file) {
			tests[s.moduleOf(file)]++
		}
		if len(found[i]) > 0 {
			census[file] = found[i]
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

// Required judges go.work: it uses each of requiredModules. The finding names go.work.
func (s Scope) Required() []string {
	var findings []string
	for _, dir := range requiredModules {
		if _, used := s.modules[dir]; !used {
			findings = append(findings, fmt.Sprintf("%s:1: testsleep: go.work uses no module root %s, whose tests the rule must read", WorkPath, dir))
		}
	}
	return findings
}

// Coverage judges a whole tree's reach: go.work uses each of requiredModules (Required), and each
// module it uses gave the rule at least one test file, as tests (Census) counts them. Each finding
// about a module names its root, at its line of go.work.
func (s Scope) Coverage(tests map[string]int) []string {
	findings := s.Required()
	for _, dir := range slices.Sorted(maps.Keys(s.modules)) {
		if tests[dir] == 0 {
			findings = append(findings, fmt.Sprintf("%s:%d: testsleep: the module root %s gave the rule no test file to read: the run's tree lacks its directory or its tests", WorkPath, s.modules[dir], dir))
		}
	}
	return findings
}

// Helper is whether the rule reads the non-test Go files of the directory dir by its path alone
// (pathClass): a test helper package of the Dispatch server tree.
func (s Scope) Helper(dir string) bool {
	return s.pathClass(dir + "/" + member)
}

// naming answers the scope with paths as its files: the tree as a list sees it, which holds the
// files that its lines name.
func (s Scope) naming(paths []string) Scope {
	s.files = map[string]bool{}
	for _, file := range paths {
		s.files[file] = true
	}
	s.sorted = slices.Sorted(maps.Keys(s.files))
	return s
}
