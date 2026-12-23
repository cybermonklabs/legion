package testsleep

import (
	"encoding/json"
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
)

// RegistryDir is the directory of the structural moves' maps (tools/moves/README.md), relative to
// the repository root.
const RegistryDir = "tools/moves/registry"

// The rule's scope is every Go file of the repository that go would read from its directory
// (Scope.eligible), the Dispatch server tree below and the helper packages below. A list line
// follows its file through the moves of RegistryDir since a change's base (WithMoves, Groups), so
// a change that records a move renames the lines of each file it moves, and the lists' comparison
// with the base's joins the two names.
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

// Scope is one tree as the rule reads it: its .go files, each by its path relative to the tree's
// root with slashes, its lists (ListName) and the directories of its Bazel packages, those that
// hold a BUILD file, and the maps of RegistryDir that a list line follows, in the order they apply
// (WithMoves).
type Scope struct {
	root     string
	files    map[string]bool
	sorted   []string
	lists    []string
	packages map[string]bool
	maps     []move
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

// ReadScope reads the tree whose root is root: its .go files, its lists and its packages (a walk
// that skips .git and node_modules). It follows no map (WithMoves).
func ReadScope(root string) (Scope, error) {
	files, packages := map[string]bool{}, map[string]bool{}
	var lists []string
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
		relative, err := filepath.Rel(root, name)
		if err != nil {
			return err
		}
		relative = filepath.ToSlash(relative)
		switch base := path.Base(relative); {
		case strings.HasSuffix(base, ".go"):
			files[relative] = true
		case base == ListName && !slices.Contains(strings.Split(relative, "/"), "testdata"):
			lists = append(lists, relative)
		case base == "BUILD.bazel" || base == "BUILD":
			packages[path.Dir(relative)] = true
		}
		return nil
	})
	if err != nil {
		return Scope{}, err
	}
	slices.Sort(lists)
	return Scope{root: root, files: files, sorted: slices.Sorted(maps.Keys(files)), lists: lists, packages: packages}, nil
}

// packageOf answers the directory of the Bazel package that holds file: the nearest directory at or
// above the file's own that holds a BUILD file, "." for the root package.
func (s Scope) packageOf(file string) string {
	dir := path.Dir(file)
	for dir != "." && !s.packages[dir] {
		dir = path.Dir(dir)
	}
	return dir
}

// packageLists answers the tree's lists that sit beside a BUILD file, and as strays the others,
// which grant nothing; in a tree that holds no BUILD file, the data of a Bazel test, each list is
// one beside its package's.
func (s Scope) packageLists() (lists, strays []string) {
	for _, file := range s.lists {
		if len(s.packages) == 0 || s.packages[path.Dir(file)] {
			lists = append(lists, file)
		} else {
			strays = append(strays, file)
		}
	}
	return lists, strays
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

// Reads is whether the rule reads the file at file (relative to the repository root) in this tree:
// a file it can read where it is (eligible), of the class the rule reads by its path (pathClass).
// No map gives a class: a moved helper is one by its new path, or by a line of HelperPackages.
func (s Scope) Reads(file string) bool {
	return s.eligible(file) && s.pathClass(file)
}

// eligible is whether a file at file is one the rule can read where it is: a .go file, wherever its
// module is, whose name and directories go reads, below no testdata or node_modules directory and
// no directory whose name starts with . or _.
func (s Scope) eligible(file string) bool {
	base := path.Base(file)
	if !strings.HasSuffix(base, ".go") || strings.HasPrefix(base, ".") || strings.HasPrefix(base, "_") {
		return false
	}
	if dir := path.Dir(file); dir != "." {
		for _, element := range strings.Split(dir, "/") {
			if element == "testdata" || element == "node_modules" || strings.HasPrefix(element, ".") || strings.HasPrefix(element, "_") {
				return false
			}
		}
	}
	return true
}

// pathClass is whether the path of file alone makes it a file the rule reads, wherever that path
// is: a _test.go file, or a non-test .go file of a package HelperPackages names, or of one of the
// Dispatch server tree with an element that ends in "test" (store/storetest, horizontest).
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
	return inTree && slices.ContainsFunc(strings.Split(dir, "/"), func(element string) bool {
		return strings.HasSuffix(element, "test")
	})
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
// real-clock sleep, with its sleeps in the order they are written. It parses on every processor:
// the repository holds some ten thousand test files, and the Bazel test that reads them is small.
// A file it cannot parse is an error that names it.
func (s Scope) Census(files []string) (map[string][]Sleep, error) {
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
	census := map[string][]Sleep{}
	for i, file := range files {
		if failed[i] != nil {
			return nil, failed[i]
		}
		if len(found[i]) > 0 {
			census[file] = found[i]
		}
	}
	return census, nil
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
