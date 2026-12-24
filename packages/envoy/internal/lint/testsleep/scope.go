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

const RegistryDir = "tools/moves/registry"

var (
	serverTree = []string{"packages/envoy/internal/dispatch", "packages/envoy/cmd/dispatch", "dispatch"}

	HelperPackages = map[string]string{
		"packages/envoy/internal/dispatch/benchtime":             "the harness that times the server's statements in its tests: a test helper, since only test files import it",
		"packages/envoy/internal/dispatch/delivery/deliveryseed": "the delivery history a test writes: a test helper, since only test files and deliverytest import it",
		"packages/envoy/internal/dispatch/pmdoc/heavybodies":     "the heavy document bodies that the reader's and the API's tests write: a test helper, since only test files import it",
	}
)

const member = "\x00.go"

type Scope struct {
	root     string
	files    map[string]bool
	sorted   []string
	lists    []string
	packages map[string]bool
	maps     []move
}

type move struct {
	ID           string   `json:"id"`
	Kind         string   `json:"kind"`
	Sources      []string `json:"sources"`
	Destinations []string `json:"destinations"`
	manifest     string
}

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

func (s Scope) packageOf(file string) string {
	dir := path.Dir(file)
	for dir != "." && !s.packages[dir] {
		dir = path.Dir(dir)
	}
	return dir
}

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

func (s Scope) Reads(file string) bool {
	return s.eligible(file) && s.pathClass(file)
}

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

func under(p, prefix string) (string, bool) {
	if p == prefix {
		return "", true
	}
	if strings.HasPrefix(p, prefix+"/") {
		return strings.TrimPrefix(p, prefix), true
	}
	return "", false
}

func (s Scope) ReadFiles() []string {
	var out []string
	for _, file := range s.sorted {
		if strings.HasSuffix(file, ".go") && s.Reads(file) {
			out = append(out, file)
		}
	}
	return out
}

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

func (s Scope) sleepsOf(file string) ([]Sleep, error) {
	return parseSleeps(filepath.Join(s.root, filepath.FromSlash(file)), nil)
}

func SleepsIn(file string, src []byte) ([]Sleep, error) {
	return parseSleeps(file, src)
}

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

func (s Scope) Helper(dir string) bool {
	return s.pathClass(dir + "/" + member)
}

func (s Scope) naming(paths []string) Scope {
	s.files = map[string]bool{}
	for _, file := range paths {
		s.files[file] = true
	}
	s.sorted = slices.Sorted(maps.Keys(s.files))
	return s
}
