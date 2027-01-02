// Package callers_test holds the list of the calls that still read or write Markdown with pmdoc, each
// under the task that moves it to a doctext.Codec.
package callers_test

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const (
	module   = "github.com/sjawhar/envoy"
	dispatch = module + "/internal/dispatch/"
	pmdoc    = dispatch + "pmdoc"
	codec    = dispatch + "doctext"
)

type classes struct{ Goes, Stays, Writers, Common []string }

func (c classes) watched() map[string]bool {
	names := map[string]bool{}
	for _, name := range slices.Concat(c.Goes, c.Writers) {
		names[name[strings.LastIndexByte(name, '.')+1:]] = true
	}
	return names
}

func (c classes) methods() map[string]bool {
	names := map[string]bool{}
	for _, name := range c.Goes {
		if _, method, ok := strings.Cut(name, "."); ok {
			names[method] = true
		}
	}
	for _, name := range c.Writers {
		if parts := strings.Split(name, "."); len(parts) > 2 {
			names[parts[len(parts)-1]] = true
		}
	}
	for _, name := range c.Common {
		delete(names, name)
	}
	return names
}

type call struct{ file, in, calls string }

func (c call) String() string { return fmt.Sprintf("%s\t%s\t%s", c.file, c.in, c.calls) }

func TestEveryFunctionOfPmdocHasAClass(t *testing.T) {
	t.Parallel()
	sorted := readClasses(t)
	for _, fault := range classFaults(readTree(t, sorted, "packages/envoy/internal/dispatch/pmdoc").functionsOf(pmdoc), sorted) {
		t.Error(fault)
	}
	if faults := classFaults([]string{"Node.ID", "ReadAnew"}, classes{Goes: []string{"Gone", "Node.ID"}, Stays: []string{"Node.ID"}}); len(faults) != 3 {
		t.Errorf("a function without a class, one with two and one that is gone give the faults %q, want three", faults)
	}
}

func classFaults(functions []string, sorted classes) []string {
	var faults []string
	for _, function := range functions {
		if goes, stays := slices.Contains(sorted.Goes, function), slices.Contains(sorted.Stays, function); goes == stays {
			faults = append(faults, fmt.Sprintf("name pmdoc.%s once in testdata/pmdoc.json: under goes where it reads or writes Markdown or applies a rule of the editor, else under stays", function))
		}
	}
	for _, name := range slices.Concat(sorted.Goes, sorted.Stays) {
		if !slices.Contains(functions, name) {
			faults = append(faults, fmt.Sprintf("pmdoc.%s is gone: take it out of testdata/pmdoc.json", name))
		}
	}
	return faults
}

func TestEveryCallThatGoesHasATask(t *testing.T) {
	t.Parallel()
	sorted := readClasses(t)
	sources := readTree(t, sorted, "packages/envoy", "dispatch/internal")
	if len(sources.files[pmdoc]) == 0 || len(sources.files[codec]) == 0 {
		t.Fatalf("the %d packages read hold no pmdoc or no doctext", len(sources.files))
	}
	sources.findACallHoweverItIsMade(t, sorted)
	for _, fault := range callFaults(sources.calls(sorted, slices.Sorted(maps.Keys(sources.files))...), readCalls(t)) {
		t.Error(fault)
	}
	listed := call{"a.go", "f", "pmdoc.Parse"}
	if faults := callFaults([]call{{"b.go", "f", "pmdoc.Parse"}}, map[call][]string{listed: {"reading", "edits"}}); len(faults) != 3 {
		t.Errorf("a call without a task, and one with two that is gone, give the faults %q, want three", faults)
	}
}

func callFaults(found []call, listed map[call][]string) []string {
	var faults []string
	for _, call := range found {
		if len(listed[call]) == 0 {
			faults = append(faults, fmt.Sprintf("no task moves this call, so it would go on reading or writing with the Go copy. Use doctext.Codec, or name the call in testdata/calls: %s", call))
		}
	}
	for call, tasks := range listed {
		if len(tasks) > 1 {
			faults = append(faults, fmt.Sprintf("the tasks %s all hold: %s", strings.Join(tasks, ", "), call))
		}
		if !slices.Contains(found, call) {
			faults = append(faults, fmt.Sprintf("the call is gone: take it out of testdata/calls/%s.json: %s", tasks[0], call))
		}
	}
	slices.Sort(faults)
	return faults
}

func (t *tree) findACallHoweverItIsMade(test *testing.T, sorted classes) {
	test.Helper()
	for name, row := range map[string]struct{ imports, body, calls string }{
		"a function":                          {`"github.com/sjawhar/envoy/internal/dispatch/pmdoc"`, `func f() { _, _ = pmdoc.Parse("") }`, "pmdoc.Parse"},
		"a function under another name":       {`other "github.com/sjawhar/envoy/internal/dispatch/pmdoc"`, `func f() { _, _ = other.Parse("") }`, "pmdoc.Parse"},
		"a function as a value":               {`"github.com/sjawhar/envoy/internal/dispatch/pmdoc"`, `var f = pmdoc.Parse`, "pmdoc.Parse"},
		"a method":                            {`"github.com/sjawhar/envoy/internal/dispatch/pmdoc"`, `func f(doc pmdoc.ValidDocument) { _, _, _ = doc.RenderWithBlockOffsets() }`, "pmdoc.ValidDocument.RenderWithBlockOffsets"},
		"a method as a value":                 {`"github.com/sjawhar/envoy/internal/dispatch/pmdoc"`, `func f(layout *pmdoc.Layout) any { return layout.Reading }`, "pmdoc.Layout.Reading"},
		"a method of a field":                 {`"github.com/sjawhar/envoy/internal/dispatch/pmdoc"`, `type kept struct{ *pmdoc.RenderedDocument }; func f(document kept) { document.Layout.Reading() }`, "pmdoc.Layout.Reading"},
		"a method of something that is lost":  {`"example.com/other"; _ "github.com/sjawhar/envoy/internal/dispatch/pmdoc"`, `func f() { other.Layout().Reading() }`, "an unread type.Reading"},
		"a common name on something lost":     {`"example.com/other"; _ "github.com/sjawhar/envoy/internal/dispatch/pmdoc"`, `func f() { other.Fault().Error() }`, ""},
		"a function's name on something else": {`"flag"; _ "github.com/sjawhar/envoy/internal/dispatch/pmdoc"`, `func f(flags *flag.FlagSet) { _ = flags.Parse(nil) }`, ""},
		"no call":                             {`"github.com/sjawhar/envoy/internal/dispatch/pmdoc"`, `func f(block *pmdoc.Node) string { return block.ID() }`, ""},
	} {
		if err := t.add("fixture/fixture.go", "fixture.go", "package fixture\nimport ("+row.imports+")\n"+row.body, sorted.watched()); err != nil {
			test.Fatalf("%s: %v", name, err)
		}
		var calls, want []string
		for _, call := range t.calls(sorted, module+"/fixture") {
			calls = append(calls, call.in+" "+call.calls)
		}
		delete(t.files, module+"/fixture")
		delete(t.reach, module+"/fixture")
		if row.calls != "" {
			want = []string{"f " + row.calls}
		}
		if !slices.Equal(calls, want) {
			test.Errorf("%s: found %q, want %q", name, calls, want)
		}
	}
}

func readClasses(t *testing.T) classes {
	t.Helper()
	var sorted classes
	readJSON(t, "testdata/pmdoc.json", &sorted)
	return sorted
}

func readCalls(t *testing.T) map[call][]string {
	t.Helper()
	files, err := filepath.Glob("testdata/calls/*.json")
	if err != nil || len(files) == 0 {
		t.Fatalf("no lists of calls: %v", err)
	}
	listed := map[call][]string{}
	for _, file := range files {
		var calls map[string]map[string][]string
		readJSON(t, file, &calls)
		for source, functions := range calls {
			for function, called := range functions {
				for _, name := range called {
					row := call{source, function, name}
					listed[row] = append(listed[row], strings.TrimSuffix(filepath.Base(file), ".json"))
				}
			}
		}
	}
	return listed
}

func readJSON(t *testing.T, file string, into any) {
	t.Helper()
	text, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(text, into); err != nil {
		t.Fatalf("%s: %v", file, err)
	}
}

type source struct {
	name   string
	syntax *ast.File
}

type tree struct {
	set      *token.FileSet
	files    map[string][]source
	declared map[string]*types.Package
	reach    map[string]bool
}

func readTree(t *testing.T, sorted classes, directories ...string) *tree {
	t.Helper()
	const root = "../../../../../.."
	read := &tree{set: token.NewFileSet(), files: map[string][]source{}, declared: map[string]*types.Package{}, reach: map[string]bool{pmdoc: true}}
	watched := sorted.watched()
	for _, directory := range directories {
		top := filepath.Join(root, directory)
		err := filepath.WalkDir(top, func(at string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				return skipOthers(top, at, entry.Name())
			}
			if !strings.HasSuffix(at, ".go") || strings.HasSuffix(at, "_test.go") {
				return nil
			}
			if built, err := build.Default.MatchFile(filepath.Dir(at), entry.Name()); err != nil || !built {
				return err
			}
			name, err := filepath.Rel(root, at)
			if err != nil {
				return err
			}
			return read.add(belowModule(filepath.ToSlash(name)), at, nil, watched)
		})
		if err != nil {
			t.Fatalf("read the sources of %s: %v", directory, err)
		}
	}
	read.dropTestPackages()
	return read
}

func belowModule(name string) string {
	if own, moved := strings.CutPrefix(name, "dispatch/internal/"); moved {
		return "internal/dispatch/" + own
	}
	return strings.TrimPrefix(name, "packages/envoy/")
}

func skipOthers(top, at, name string) error {
	if at == top {
		return nil
	}
	if name == "testdata" || name == "node_modules" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
		return filepath.SkipDir
	}
	if _, err := os.Stat(filepath.Join(at, "go.mod")); err == nil {
		return filepath.SkipDir
	}
	return nil
}

func (t *tree) add(name, at string, text any, watched map[string]bool) error {
	syntax, err := parser.ParseFile(t.set, at, text, parser.SkipObjectResolution)
	if err != nil {
		return err
	}
	for _, declaration := range syntax.Decls {
		if function, ok := declaration.(*ast.FuncDecl); ok && function.Body != nil && !holds(function.Body, watched) {
			function.Body = nil
		}
	}
	in := module
	if directory := path.Dir(name); directory != "." {
		in += "/" + directory
	}
	t.files[in] = append(t.files[in], source{name, syntax})
	return nil
}

func holds(node ast.Node, watched map[string]bool) bool {
	found := false
	ast.Inspect(node, func(part ast.Node) bool {
		if name, ok := part.(*ast.Ident); ok {
			found = found || watched[name.Name]
		}
		return !found
	})
	return found
}

var testDirectory = regexp.MustCompile(`test(?:/|$)`)

func (t *tree) dropTestPackages() {
	maps.DeleteFunc(t.files, func(in string, files []source) bool {
		return testDirectory.MatchString(in) && slices.Contains(importsOf(files), "testing")
	})
}

func importsOf(files []source) []string {
	var imports []string
	for _, file := range files {
		for _, spec := range file.syntax.Imports {
			if imported, err := strconv.Unquote(spec.Path.Value); err == nil {
				imports = append(imports, imported)
			}
		}
	}
	return imports
}

func (t *tree) functionsOf(in string) []string {
	var functions []string
	for _, file := range t.files[in] {
		for name, part := range partsOf(file.syntax) {
			if _, ok := part.(*ast.FuncDecl); ok && !slices.ContainsFunc(strings.Split(name, "."), func(part string) bool { return !ast.IsExported(part) }) {
				functions = append(functions, name)
			}
		}
	}
	slices.Sort(functions)
	return functions
}

func partsOf(file *ast.File) func(func(string, ast.Node) bool) {
	return func(yield func(string, ast.Node) bool) {
		for _, declaration := range file.Decls {
			switch declaration := declaration.(type) {
			case *ast.FuncDecl:
				if !yield(receiverOf(declaration)+declaration.Name.Name, declaration) {
					return
				}
			case *ast.GenDecl:
				for _, spec := range declaration.Specs {
					if value, ok := spec.(*ast.ValueSpec); ok && !yield(value.Names[0].Name, value) {
						return
					}
				}
			}
		}
	}
}

func receiverOf(function *ast.FuncDecl) string {
	name := ""
	if function.Recv != nil {
		ast.Inspect(function.Recv.List[0].Type, func(node ast.Node) bool {
			if of, ok := node.(*ast.Ident); ok && name == "" {
				name = of.Name + "."
			}
			return name == ""
		})
	}
	return name
}

func (t *tree) Import(imported string) (*types.Package, error) {
	if declared := t.declared[imported]; declared != nil {
		return declared, nil
	}
	if imported == "unsafe" {
		return types.Unsafe, nil
	}
	var declared *types.Package
	if _, ours := t.files[imported]; ours {
		declared = t.check(imported, nil)
	} else {
		declared = types.NewPackage(imported, path.Base(imported))
		declared.MarkComplete()
	}
	t.declared[imported] = declared
	return declared, nil
}

func (t *tree) check(in string, info *types.Info) *types.Package {
	files := make([]*ast.File, 0, len(t.files[in]))
	for _, file := range t.files[in] {
		files = append(files, file.syntax)
	}
	config := types.Config{Importer: t, Error: func(error) {}, IgnoreFuncBodies: info == nil, FakeImportC: true}
	checked, _ := config.Check(in, t.set, files, info)
	return checked
}

func (t *tree) reaches(in string) bool {
	if reaches, known := t.reach[in]; known {
		return reaches
	}
	t.reach[in] = slices.ContainsFunc(importsOf(t.files[in]), t.reaches)
	return t.reach[in]
}

func (t *tree) calls(sorted classes, packages ...string) []call {
	listed, stays, watched, methods := map[string]bool{}, map[string]bool{}, sorted.watched(), sorted.methods()
	for _, name := range sorted.Writers {
		listed[name] = true
	}
	for _, name := range sorted.Goes {
		listed["pmdoc."+name] = true
	}
	for _, name := range sorted.Stays {
		stays["pmdoc."+name] = true
	}
	var calls []call
	for _, in := range packages {
		if in == pmdoc || in == codec || !t.reaches(in) || !slices.ContainsFunc(t.files[in], func(file source) bool { return holds(file.syntax, watched) }) {
			continue
		}
		info := &types.Info{Uses: map[*ast.Ident]types.Object{}}
		t.check(in, info)
		for _, file := range t.files[in] {
			for where, part := range partsOf(file.syntax) {
				ast.Inspect(part, func(node ast.Node) bool {
					switch node := node.(type) {
					case *ast.Ident:
						if name := nameOf(info.Uses[node]); listed[name] || strings.HasPrefix(name, "pmdoc.") && !stays[name] {
							calls = append(calls, call{file.name, where, name})
						}
					case *ast.SelectorExpr:
						if methods[node.Sel.Name] && info.Uses[node.Sel] == nil && !ofAPackage(node.X, info) {
							calls = append(calls, call{file.name, where, "an unread type." + node.Sel.Name})
						}
					}
					return true
				})
			}
		}
	}
	slices.SortFunc(calls, func(one, other call) int { return strings.Compare(one.String(), other.String()) })
	return slices.Compact(calls)
}

func ofAPackage(of ast.Expr, info *types.Info) bool {
	name, ok := of.(*ast.Ident)
	if !ok {
		return false
	}
	_, imported := info.Uses[name].(*types.PkgName)
	return imported
}

func nameOf(object types.Object) string {
	function, ok := object.(*types.Func)
	if !ok || function.Pkg() == nil || !strings.HasPrefix(function.Pkg().Path(), dispatch) {
		return ""
	}
	name := strings.TrimPrefix(function.Pkg().Path(), dispatch) + "."
	if receiver := function.Signature().Recv(); receiver != nil {
		of := types.Unalias(receiver.Type())
		if pointer, ok := of.(*types.Pointer); ok {
			of = types.Unalias(pointer.Elem())
		}
		named, ok := of.(*types.Named)
		if !ok {
			return ""
		}
		name += named.Obj().Name() + "."
	}
	return name + function.Name()
}
