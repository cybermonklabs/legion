package api

// c-tree-read-bound: no flag, setting or environment variable of the server reaches the node limit
// of the tree read, because only newTestServer sets Deps.IssueTreePageSize. This search reads every
// Go file of packages/envoy outside the _test.go files as the parser does and finds each write of
// the field that issueTreePageSizeWritesIn names: each form Go writes the field in by its name, and
// a pointer to a whole Deps, which a decoder of a flag, a setting or an environment variable that
// writes each field by its name (encoding/json's Unmarshal) needs. It does not see a write that
// reaches the field neither by its name nor through a pointer to a whole Deps that it sees made: a
// decode into a value that holds a Deps, through that value's address, or reflection over a Deps
// that reflection itself makes (reflect.New). The check's median stage greps for an assignment of
// the field, and tree-read-db-medians.sh, which that stage runs, searches the same files for each
// form Go writes the field in by its name. TestTheTreeReadAnswersTheSkeletonWithinItsBounds, which
// the check's job stage runs, calls this search first, and TestNoFileOutsideTheTestsWritesIssueTreePageSize
// runs it in every build of this package's tests.

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// issueTreePageSizeField is the name of the server's node limit of the tree read, the field of Deps
// (api/server.go) that only newTestServer sets.
const issueTreePageSizeField = "IssueTreePageSize"

// issueTreePageSizeWrite is one write of the field: the file, as its path from the repository root,
// the line, and the form of the write.
type issueTreePageSizeWrite struct {
	file string
	line int
	form string
}

func (write issueTreePageSizeWrite) String() string {
	return fmt.Sprintf("%s:%d: %s", write.file, write.line, write.form)
}

// dispatchAPIImport is the import path of this package, which declares Deps.
const dispatchAPIImport = "github.com/sjawhar/envoy/internal/dispatch/api"

// issueTreePageSizeSource is one Go file the search reads: its name, as its path from the
// repository root, and its syntax.
type issueTreePageSizeSource struct {
	name  string
	files *token.FileSet
	file  *ast.File
}

// issueTreePageSizeWholeDeps is what the search knows of a whole Deps from every file it reads: the
// struct fields declared a Deps, an embedded Deps among them, and the functions that answer a Deps
// first, each by its key (wholeDepsKey).
type issueTreePageSizeWholeDeps struct {
	fields    map[string]bool
	functions map[string]bool
}

// wholeDepsKey is the key of a field or a function named name that a file of the directory dir
// declares or names: an exported name alone, since a file of any directory names it, and an
// unexported one with its directory, since only a file of that directory names it.
func wholeDepsKey(dir, name string) string {
	if token.IsExported(name) {
		return name
	}
	return dir + "#" + name
}

// dispatchDepsNamer answers whether a type expression of source names the Deps of this package, by
// the names source has for it: Deps in a file of this package's directory or one that imports it
// with a dot, and <name>.Deps for each name source imports it under.
func dispatchDepsNamer(source issueTreePageSizeSource) func(ast.Expr) bool {
	dir := path.Dir(source.name)
	own := dir == "internal/dispatch/api" || strings.HasSuffix(dir, "/internal/dispatch/api")
	imported := map[string]bool{}
	for _, spec := range source.file.Imports {
		if importPath, err := strconv.Unquote(spec.Path.Value); err != nil || importPath != dispatchAPIImport {
			continue
		}
		switch {
		case spec.Name == nil:
			imported["api"] = true
		case spec.Name.Name == ".":
			own = true
		case spec.Name.Name != "_":
			imported[spec.Name.Name] = true
		}
	}
	return func(typ ast.Expr) bool {
		switch typ := ast.Unparen(typ).(type) {
		case *ast.Ident:
			return own && typ.Name == "Deps"
		case *ast.SelectorExpr:
			name, ok := typ.X.(*ast.Ident)
			return ok && imported[name.Name] && typ.Sel.Name == "Deps"
		}
		return false
	}
}

// issueTreePageSizeWholeDepsOf is what sources declare of a whole Deps: each struct field declared
// a Deps, and each function whose first result is a Deps.
func issueTreePageSizeWholeDepsOf(sources []issueTreePageSizeSource) issueTreePageSizeWholeDeps {
	whole := issueTreePageSizeWholeDeps{fields: map[string]bool{}, functions: map[string]bool{}}
	for _, source := range sources {
		dir, isDeps := path.Dir(source.name), dispatchDepsNamer(source)
		ast.Inspect(source.file, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.StructType:
				for _, field := range node.Fields.List {
					if !isDeps(field.Type) {
						continue
					}
					if len(field.Names) == 0 {
						whole.fields[wholeDepsKey(dir, "Deps")] = true
					}
					for _, name := range field.Names {
						whole.fields[wholeDepsKey(dir, name.Name)] = true
					}
				}
			case *ast.FuncDecl:
				if results := node.Type.Results; results != nil && len(results.List) > 0 && isDeps(results.List[0].Type) {
					whole.functions[wholeDepsKey(dir, node.Name.Name)] = true
				}
			}
			return true
		})
	}
	return whole
}

// issueTreePageSizeWritesIn is each write of the field that source holds. By the field's name, in
// each form Go writes a field: an assignment, of any operator, among them each target of a tuple, of
// a range clause and of a select case; an increment or a decrement; its address taken, which a write
// through a pointer, and each function handed one (fmt.Sscan, flag.IntVar), needs; a key of a
// composite literal; a literal of a type named Deps that keys no field, which writes every field in
// order; and a string that names it, as reflection's FieldByName names a field it then sets. And
// through a pointer to a whole Deps, which a decoder that writes each field by its name needs
// (json.Unmarshal(data, &deps)): the address of a whole Deps taken, a Deps literal's among them, and
// a Deps made by new. A whole Deps is a parameter, result or variable declared a Deps, a variable
// given one (a Deps literal, a whole Deps, or a call of a function whose first result is a Deps), or
// a field declared one (whole). A read of the field, its declaration, a comment that names it, and a
// whole Deps handed on by value are none of these.
func issueTreePageSizeWritesIn(source issueTreePageSizeSource, whole issueTreePageSizeWholeDeps) []issueTreePageSizeWrite {
	files, file := source.files, source.file
	var writes []issueTreePageSizeWrite
	found := func(at token.Pos, form string) {
		writes = append(writes, issueTreePageSizeWrite{file: source.name, line: files.Position(at).Line, form: form})
	}
	ast.Inspect(file, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.AssignStmt:
			for _, target := range node.Lhs {
				if !namesIssueTreePageSize(target) {
					continue
				}
				form := "an assignment (" + node.Tok.String() + ")"
				if len(node.Lhs) > 1 {
					form = "a target of a tuple assignment (" + node.Tok.String() + ")"
				}
				found(target.Pos(), form)
			}
		case *ast.IncDecStmt:
			if namesIssueTreePageSize(node.X) {
				found(node.Pos(), "an increment or decrement ("+node.Tok.String()+")")
			}
		case *ast.RangeStmt:
			for _, target := range []ast.Expr{node.Key, node.Value} {
				if target != nil && namesIssueTreePageSize(target) {
					found(target.Pos(), "a target of a range clause ("+node.Tok.String()+")")
				}
			}
		case *ast.UnaryExpr:
			if node.Op == token.AND && namesIssueTreePageSize(node.X) {
				found(node.Pos(), "its address taken (&), which a write through a pointer needs")
			}
		case *ast.KeyValueExpr:
			if key, ok := node.Key.(*ast.Ident); ok && key.Name == issueTreePageSizeField {
				found(node.Pos(), "a key of a composite literal")
			}
		case *ast.CompositeLit:
			if namesDeps(node.Type) && len(node.Elts) > 0 && !slices.ContainsFunc(node.Elts, func(element ast.Expr) bool {
				_, keyed := element.(*ast.KeyValueExpr)
				return keyed
			}) {
				found(node.Pos(), "a literal of Deps that keys no field, which writes every field in order")
			}
		case *ast.BasicLit:
			if node.Kind != token.STRING {
				return true
			}
			if value, err := strconv.Unquote(node.Value); err == nil && value == issueTreePageSizeField {
				found(node.Pos(), "a string naming the field, as reflection's FieldByName names a field it sets")
			}
		}
		return true
	})
	issueTreePageSizeWholeDepsWritesIn(source, whole, found)
	return writes
}

// issueTreePageSizeWholeDepsWritesIn hands found each pointer to a whole Deps that source makes: the
// address of a whole Deps taken (&), and a Deps made by new. A whole Deps is read in each top-level
// declaration of source: a variable of source's package level, a parameter, result or receiver
// declared a Deps, a variable declared one or given one, as issueTreePageSizeWritesIn says, and a
// field that whole holds.
func issueTreePageSizeWholeDepsWritesIn(source issueTreePageSizeSource, whole issueTreePageSizeWholeDeps, found func(token.Pos, string)) {
	dir, isDeps := path.Dir(source.name), dispatchDepsNamer(source)
	packageLevel := map[string]bool{}
	for _, declaration := range source.file.Decls {
		if general, ok := declaration.(*ast.GenDecl); ok && general.Tok == token.VAR {
			holdWholeDeps(general, packageLevel, isDeps, whole, dir)
		}
	}
	for _, declaration := range source.file.Decls {
		held := maps.Clone(packageLevel)
		holdWholeDeps(declaration, held, isDeps, whole, dir)
		ast.Inspect(declaration, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.UnaryExpr:
				if node.Op == token.AND && holdsWholeDeps(node.X, held, isDeps, whole, dir) {
					found(node.Pos(), "the address of a whole Deps taken (&), which a decoder that writes each field by its name needs (json.Unmarshal(data, &deps))")
				}
			case *ast.CallExpr:
				if function, ok := ast.Unparen(node.Fun).(*ast.Ident); ok && function.Name == "new" && len(node.Args) == 1 && isDeps(node.Args[0]) {
					found(node.Pos(), "a Deps made by new, a pointer to a whole Deps that a decoder writes each field through")
				}
			}
			return true
		})
	}
}

// holdWholeDeps adds to held, in the order declaration declares them, the name of each variable it
// declares that holds a whole Deps: a parameter, result or receiver declared a Deps, a variable
// declared one, and a variable given one (holdsWholeDeps), in a declaration or a short one.
func holdWholeDeps(declaration ast.Node, held map[string]bool, isDeps func(ast.Expr) bool, whole issueTreePageSizeWholeDeps, dir string) {
	fields := func(list *ast.FieldList) {
		if list == nil {
			return
		}
		for _, field := range list.List {
			if isDeps(field.Type) {
				for _, name := range field.Names {
					held[name.Name] = true
				}
			}
		}
	}
	given := func(names []*ast.Ident, values []ast.Expr) {
		for index, name := range names {
			if name == nil {
				continue
			}
			if len(values) == len(names) && holdsWholeDeps(values[index], held, isDeps, whole, dir) ||
				index == 0 && len(values) == 1 && len(names) > 1 && holdsWholeDeps(values[0], held, isDeps, whole, dir) {
				held[name.Name] = true
			}
		}
	}
	ast.Inspect(declaration, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.FuncDecl:
			fields(node.Recv)
		case *ast.FuncType:
			fields(node.Params)
			fields(node.Results)
		case *ast.ValueSpec:
			if node.Type != nil {
				if isDeps(node.Type) {
					for _, name := range node.Names {
						held[name.Name] = true
					}
				}
				return true
			}
			given(node.Names, node.Values)
		case *ast.AssignStmt:
			if node.Tok != token.DEFINE {
				return true
			}
			names := make([]*ast.Ident, len(node.Lhs))
			for index, target := range node.Lhs {
				names[index], _ = target.(*ast.Ident)
			}
			given(names, node.Rhs)
		}
		return true
	})
}

// holdsWholeDeps reports whether expression, its parentheses taken off, is a whole Deps: a Deps
// literal, a variable held holds, a field whole holds, or a call of a function whose first result
// whole holds is a Deps.
func holdsWholeDeps(expression ast.Expr, held map[string]bool, isDeps func(ast.Expr) bool, whole issueTreePageSizeWholeDeps, dir string) bool {
	switch expression := ast.Unparen(expression).(type) {
	case *ast.CompositeLit:
		return isDeps(expression.Type)
	case *ast.Ident:
		return held[expression.Name]
	case *ast.SelectorExpr:
		return whole.fields[wholeDepsKey(dir, expression.Sel.Name)]
	case *ast.CallExpr:
		switch function := ast.Unparen(expression.Fun).(type) {
		case *ast.Ident:
			return whole.functions[wholeDepsKey(dir, function.Name)]
		case *ast.SelectorExpr:
			return whole.functions[wholeDepsKey(dir, function.Sel.Name)]
		}
	}
	return false
}

// namesIssueTreePageSize reports whether expression, its parentheses taken off, selects the field.
func namesIssueTreePageSize(expression ast.Expr) bool {
	for {
		inner, ok := expression.(*ast.ParenExpr)
		if !ok {
			break
		}
		expression = inner.X
	}
	selector, ok := expression.(*ast.SelectorExpr)
	return ok && selector.Sel.Name == issueTreePageSizeField
}

// namesDeps reports whether the type of a composite literal is named Deps, in this package or
// selected from another.
func namesDeps(typ ast.Expr) bool {
	switch typ := typ.(type) {
	case *ast.Ident:
		return typ.Name == "Deps"
	case *ast.SelectorExpr:
		return typ.Sel.Name == "Deps"
	}
	return false
}

// issueTreePageSizeWritesUnder is each write of the field in the Go files under root outside the
// _test.go files, every directory read, each file named shown joined with its path from root, and
// how many Go files it read. It parses each file that names the field or Deps, since a file that
// names neither can write the field in none of the forms issueTreePageSizeWritesIn finds, then
// reads what they declare of a whole Deps (issueTreePageSizeWholeDepsOf), then each one's writes. A
// file it cannot read, or that names the field or Deps and does not parse, answers an error naming
// it, since the search cannot then say it holds no write.
func issueTreePageSizeWritesUnder(root, shown string) ([]issueTreePageSizeWrite, int, error) {
	var sources []issueTreePageSizeSource
	read := 0
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			return nil
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		name := filepath.ToSlash(filepath.Join(shown, relative))
		src, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("read %s: %w", name, err)
		}
		read++
		if !bytes.Contains(src, []byte(issueTreePageSizeField)) && !bytes.Contains(src, []byte("Deps")) {
			return nil
		}
		files := token.NewFileSet()
		file, err := parser.ParseFile(files, name, src, parser.SkipObjectResolution)
		if err != nil {
			return fmt.Errorf("parse %s, which names %s or Deps: %w", name, issueTreePageSizeField, err)
		}
		sources = append(sources, issueTreePageSizeSource{name: name, files: files, file: file})
		return nil
	})
	if err != nil {
		return nil, read, err
	}
	whole := issueTreePageSizeWholeDepsOf(sources)
	var writes []issueTreePageSizeWrite
	for _, source := range sources {
		writes = append(writes, issueTreePageSizeWritesIn(source, whole)...)
	}
	return writes, read, nil
}

// issueTreePageSizePlanted is a write of the field in each form issueTreePageSizeWritesIn finds, by
// that form: the body of a function of a planted file of its own, whose write stands on the line
// that ends `// the write`.
var issueTreePageSizePlanted = map[string]string{
	"assignment":               "deps.IssueTreePageSize = limit // the write",
	"assignment-parenthesized": "(deps.IssueTreePageSize) = limit // the write",
	"assignment-operator":      "deps.IssueTreePageSize += limit // the write",
	"increment":                "deps.IssueTreePageSize++ // the write",
	"decrement":                "deps.IssueTreePageSize-- // the write",
	"tuple":                    "limit, deps.IssueTreePageSize = 3, limit // the write",
	"range":                    "for deps.IssueTreePageSize = range limit { // the write\n\t}",
	"select":                   "select {\n\tcase deps.IssueTreePageSize = <-limits: // the write\n\t}",
	"pointer":                  "pointer := &deps.IssueTreePageSize // the write\n\t*pointer = limit",
	"function":                 "fmt.Sscan(os.Getenv(\"DISPATCH_ISSUE_TREE_PAGE_SIZE\"), &deps.IssueTreePageSize) // the write",
	"keyed-literal":            "*deps = api.Deps{IssueTreePageSize: limit} // the write",
	"unkeyed-literal":          "*deps = api.Deps{nil, limit} // the write",
	"reflection":               "reflect.ValueOf(deps).Elem().FieldByName(\"IssueTreePageSize\").SetInt(int64(limit)) // the write",
}

// issueTreePageSizeRead is a planted file that reads the field, declares it and names it in a
// comment, and writes it in none of those, so the search finds no write in it.
const issueTreePageSizeRead = `package planted

// Deps.IssueTreePageSize = 2 is a comment, and no write.
type Deps struct {
	IssueTreePageSize int
}

func read(deps *Deps, fallback int) int {
	limit := deps.IssueTreePageSize
	return cmp.Or(limit, deps.IssueTreePageSize, fallback)
}
`

// issueTreePageSizePlantedWhole is a write of the field through a pointer to a whole Deps in each
// form issueTreePageSizeWritesIn finds, by that form: a planted file of its own, at its path under
// the planted directory, whose write stands on the line that ends `// the write`. A file under
// internal/dispatch/api is of the package that declares Deps, which names it Deps
// (issueTreePageSizeDeclared declares it there); the others import that package. The first is a
// decode of an environment variable over the whole of a Deps a function is handed, which sets the
// field where the JSON holds its key.
var issueTreePageSizePlantedWhole = map[string]struct{ path, source string }{
	"whole-parameter": {"planted_whole_parameter.go", `package planted

import (
	"encoding/json"
	"os"

	"github.com/sjawhar/envoy/internal/dispatch/api"
)

func plant(deps api.Deps) {
	_ = json.Unmarshal([]byte(os.Getenv("DISPATCH_DEPS")), &deps) // the write
	api.Register(nil, nil, deps)
}
`},
	"whole-variable": {"planted_whole_variable.go", `package planted

import (
	"encoding/json"
	"os"

	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
)

var deps dispatchapi.Deps

func plant() {
	_ = json.NewDecoder(os.Stdin).Decode(&deps) // the write
}
`},
	"whole-literal": {"planted_whole_literal.go", `package planted

import (
	"encoding/json"

	"github.com/sjawhar/envoy/internal/dispatch/api"
)

func plant(data []byte) {
	deps := api.Deps{Clock: nil}
	_ = json.Unmarshal(data, &deps) // the write
}
`},
	"whole-result": {"planted_whole_result.go", `package planted

import (
	"encoding/json"

	"github.com/sjawhar/envoy/internal/dispatch/api"
)

func plant(data []byte) error {
	deps, err := api.NewDeps(api.DepsInput{})
	_ = json.Unmarshal(data, &deps) // the write
	return err
}
`},
	"whole-copy": {"planted_whole_copy.go", `package planted

import (
	"encoding/json"

	"github.com/sjawhar/envoy/internal/dispatch/api"
)

func plant(given api.Deps, data []byte) {
	deps := given
	_ = json.Unmarshal(data, &deps) // the write
}
`},
	"whole-field": {"planted_whole_field.go", `package planted

import (
	"encoding/json"

	"github.com/sjawhar/envoy/internal/dispatch/api"
)

type holder struct {
	deps api.Deps
}

func plant(h *holder, data []byte) {
	_ = json.Unmarshal(data, &h.deps) // the write
}
`},
	"whole-embedded": {"planted_whole_embedded.go", `package planted

import (
	"encoding/json"

	"github.com/sjawhar/envoy/internal/dispatch/api"
)

type holder struct {
	api.Deps
}

func plant(h *holder, data []byte) {
	_ = json.Unmarshal(data, &h.Deps) // the write
}
`},
	"whole-field-of-api": {"internal/dispatch/api/planted_whole_server.go", `package api

import "encoding/json"

type plantedServer struct {
	deps Deps
}

func (s *plantedServer) plant(data []byte) {
	_ = json.Unmarshal(data, &s.deps) // the write
}
`},
	"whole-new": {"planted_whole_new.go", `package planted

import (
	"encoding/json"

	"github.com/sjawhar/envoy/internal/dispatch/api"
)

func plant(data []byte) {
	deps := new(api.Deps) // the write
	_ = json.Unmarshal(data, deps)
}
`},
	"whole-pointer-literal": {"planted_whole_pointer_literal.go", `package planted

import (
	"encoding/json"

	"github.com/sjawhar/envoy/internal/dispatch/api"
)

func plant(data []byte) {
	deps := &api.Deps{} // the write
	_ = json.Unmarshal(data, deps)
}
`},
}

// issueTreePageSizeDeclared is a planted file of the package that declares Deps, at
// internal/dispatch/api under the planted directory: it declares Deps and a function whose first
// result is a Deps, which issueTreePageSizePlantedWhole's whole-result calls, and writes the field
// in no form.
const issueTreePageSizeDeclared = `package api

type Deps struct {
	Clock             any
	IssueTreePageSize int
}

type DepsInput struct{}

func NewDeps(input DepsInput) (Deps, error) {
	return Deps{}, nil
}
`

// issueTreePageSizeWholeRead is a planted file that hands a whole Deps on by value, copies one, and
// takes the address of a field of a value that holds one, and makes no pointer to a whole Deps, so
// the search finds no write in it.
const issueTreePageSizeWholeRead = `package planted

import (
	"cmp"
	"encoding/json"

	"github.com/sjawhar/envoy/internal/dispatch/api"
)

type keeper struct {
	deps  api.Deps
	limit int
}

func read(deps api.Deps, k *keeper, data []byte) int {
	api.Register(nil, nil, deps)
	held := k.deps
	_ = json.Unmarshal(data, &k.limit)
	limit := &k.limit
	return cmp.Or(*limit, held.IssueTreePageSize, deps.IssueTreePageSize)
}
`

// requireIssueTreePageSizeUnset holds every Go file of packages/envoy outside the _test.go files to
// no write of Deps.IssueTreePageSize, in any form issueTreePageSizeWritesIn finds, and fails naming
// file:line and the form of each it finds. Before that it runs the same search over planted files
// in a directory of the test's own: one for each form, alone, which it must find on the line the
// planted file marks and nowhere else; three that read the field or a whole Deps alone, one of them
// declaring Deps, where it must find nothing; and one _test.go file that writes it, which it must
// not read. So a search that matched nothing cannot read as clean.
func requireIssueTreePageSizeUnset(t *testing.T) {
	t.Helper()
	planted := t.TempDir()
	plant := func(name, source string) {
		file := filepath.Join(planted, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatalf("plant %s: %v", name, err)
		}
		if err := os.WriteFile(file, []byte(source), 0o644); err != nil {
			t.Fatalf("plant %s: %v", name, err)
		}
	}
	want := map[string]int{}
	marked := func(name, source string) {
		lines := strings.Split(source, "\n")
		want["planted/"+name] = slices.IndexFunc(lines, func(line string) bool { return strings.HasSuffix(line, "// the write") }) + 1
		plant(name, source)
	}
	forms := slices.Sorted(maps.Keys(issueTreePageSizePlanted))
	for _, form := range forms {
		marked("planted_"+strings.ReplaceAll(form, "-", "_")+".go",
			"package planted\n\nfunc plant(deps *api.Deps, limit int, limits chan int) {\n\t"+issueTreePageSizePlanted[form]+"\n}\n")
	}
	wholeForms := slices.Sorted(maps.Keys(issueTreePageSizePlantedWhole))
	for _, form := range wholeForms {
		marked(issueTreePageSizePlantedWhole[form].path, issueTreePageSizePlantedWhole[form].source)
	}
	forms = append(forms, wholeForms...)
	reads := map[string]string{
		"planted_read.go":                       issueTreePageSizeRead,
		"planted_whole_read.go":                 issueTreePageSizeWholeRead,
		"internal/dispatch/api/planted_deps.go": issueTreePageSizeDeclared,
	}
	for name, source := range reads {
		plant(name, source)
	}
	plant("planted_write_test.go", "package planted\n\nfunc plant(deps *api.Deps) { deps.IssueTreePageSize = 2 }\n")
	found, read, err := issueTreePageSizeWritesUnder(planted, "planted")
	if err != nil {
		t.Fatalf("c-tree-read-bound: search the planted files for a write of Deps.IssueTreePageSize: %v", err)
	}
	got := map[string][]int{}
	for _, write := range found {
		got[write.file] = append(got[write.file], write.line)
	}
	for file, line := range want {
		if !slices.Equal(got[file], []int{line}) {
			t.Errorf("c-tree-read-bound: the search for a write of Deps.IssueTreePageSize finds it at the lines %v of %s, want the planted line %d alone",
				got[file], file, line)
		}
	}
	for file, lines := range got {
		if _, planted := want[file]; !planted {
			t.Errorf("c-tree-read-bound: the search for a write of Deps.IssueTreePageSize finds it at the lines %v of %s, which writes none or is a test", lines, file)
		}
	}
	if read != len(want)+len(reads) {
		t.Errorf("c-tree-read-bound: the search for a write of Deps.IssueTreePageSize read %d planted Go files, want the %d outside the _test.go files", read, len(want)+len(reads))
	}
	if t.Failed() {
		t.Fatalf("c-tree-read-bound: the search for a write of Deps.IssueTreePageSize misses a planted write, so it cannot hold packages/envoy to none")
	}

	module, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatalf("find the module root: %v", err)
	}
	writes, read, err := issueTreePageSizeWritesUnder(module, "packages/envoy")
	if err != nil {
		t.Fatalf("c-tree-read-bound: search packages/envoy for a write of Deps.IssueTreePageSize: %v", err)
	}
	for _, write := range writes {
		t.Errorf("c-tree-read-bound: a file outside _test.go sets Deps.IssueTreePageSize: %s", write)
	}
	if len(writes) == 0 {
		t.Logf("c-tree-read-bound: no file outside _test.go sets Deps.IssueTreePageSize: %d Go files of packages/envoy read, and the search found the write "+
			"of each of the %d planted forms on its line alone (%s)", read, len(forms), strings.Join(forms, ", "))
	}
}

// TestNoFileOutsideTheTestsWritesIssueTreePageSize is c-tree-read-bound's search for a write of
// Deps.IssueTreePageSize (requireIssueTreePageSizeUnset), in every build of this package's tests.
func TestNoFileOutsideTheTestsWritesIssueTreePageSize(t *testing.T) {
	t.Parallel()
	requireIssueTreePageSizeUnset(t)
}
