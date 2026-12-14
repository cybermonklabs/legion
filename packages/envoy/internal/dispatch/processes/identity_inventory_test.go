package processes

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Register registers a process under the instance id it is given (Instance.ID), the one its
// composition root made before anything connected, and refuses an Instance that names none, writing
// nothing: it makes no id of its own.
func TestRegisterRefusesAnEmptyInstanceID(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	refused, err := Register(ctx, database.Pool, Instance{ID: "", Commit: "c1", SigningKeys: fingerprints(t, "K0")})
	if err == nil {
		_ = refused.Deregister(ctx)
		t.Fatalf("Register of an Instance with no ID admitted it as %s, want a refusal", refused.ID)
	}
	if !strings.Contains(err.Error(), "Instance.ID") {
		t.Errorf("Register of an Instance with no ID answered %v, want a refusal naming Instance.ID", err)
	}
	var rows int
	if err := database.Pool.QueryRow(ctx, `select count(*) from server_processes`).Scan(&rows); err != nil {
		t.Fatalf("count the registry's rows: %v", err)
	}
	if rows != 0 {
		t.Errorf("the refused Register left %d rows in server_processes, want none", rows)
	}
	id := uuid.NewString()
	registration, err := Register(ctx, database.Pool, Instance{ID: id, Commit: "c1", SigningKeys: fingerprints(t, "K0")})
	if err != nil {
		t.Fatalf("register an Instance with an ID: %v", err)
	}
	t.Cleanup(func() { _ = registration.Deregister(context.Background()) })
	if registration.ID != id {
		t.Errorf("Register of an Instance with ID %s registered %s, want the ID it was given", id, registration.ID)
	}
	liveProcess(t, database, id)
}

// The import paths whose composite literals TestEveryDocsDepsAndRegisterCallNamesAnIdentity reads.
const (
	docsImport      = "github.com/sjawhar/envoy/internal/dispatch/docs"
	processesImport = "github.com/sjawhar/envoy/internal/dispatch/processes"
)

// minimumDepsLiterals is fewer docs.Deps literals than the module holds, so a walk that read too
// few files to hold them, as one from the wrong root or a runfiles tree without the module's tests
// would, fails rather than passes.
const minimumDepsLiterals = 250

// Every docs.Deps literal in packages/envoy, production code and tests alike, names the process
// id the document service runs under (ProcessID), and every processes.Instance literal names the
// instance id it registers under (ID): docs.New panics on an empty ProcessID and Register refuses an
// empty ID, so a literal without one would fail only when it runs. The test reads the literals
// themselves from every Go file under packages/envoy, whatever its build tags, with go/parser:
// docs.Deps and processes.Instance under whatever name a file imports them, Deps inside the docs
// package and Instance inside this one, element literals whose type a slice or a map of them
// elides included. Other packages' own Deps and Instance types, outbox's Deps and api's among them,
// are other types. One shape is exempt, since it never reaches docs.New:
// documentDeps(…, docs.Deps{…}).Origins, cmd/dispatch's read of the origins documentDeps builds.
// Under go test it reads the checkout above its working directory; under Bazel, its target's
// runfiles, which hold the whole tree as data (processes_identity_inventory_test).
func TestEveryDocsDepsAndRegisterCallNamesAnIdentity(t *testing.T) {
	t.Parallel()
	root := repositoryRootAbove(t)
	module := filepath.Join(root, "packages", "envoy")
	fset := token.NewFileSet()
	var deps, instances int
	var missing []string
	err := filepath.WalkDir(module, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := entry.Name()
		if entry.IsDir() {
			if path != module && (name == "testdata" || name == "node_modules" || name == "vendor" ||
				strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, ".go") {
			return nil
		}
		file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		directory := filepath.ToSlash(filepath.Dir(relative))
		literals := identityLiterals{
			deps:     typeNamed(file, docsImport, "Deps", directory == "packages/envoy/internal/dispatch/docs"),
			instance: typeNamed(file, processesImport, "Instance", directory == "packages/envoy/internal/dispatch/processes"),
		}
		literals.walk(file, func(literal *ast.CompositeLit, kind literalKind, exempt bool) {
			if kind == depsKind {
				deps++
			} else {
				instances++
			}
			if !exempt && !setsField(literal, kind.field) {
				missing = append(missing, fset.Position(literal.Pos()).String()+": a "+kind.name+" literal sets no "+kind.field)
			}
		})
		return nil
	})
	if err != nil {
		t.Fatalf("read the Go files under %s: %v", module, err)
	}
	if deps < minimumDepsLiterals {
		t.Fatalf("found %d docs.Deps literals under %s, want at least %d: the walk read too few files to judge", deps, module, minimumDepsLiterals)
	}
	for _, line := range missing {
		t.Error(line)
	}
	t.Logf("read %d docs.Deps and %d processes.Instance literals", deps, instances)
}

// repositoryRootAbove is the nearest directory at or above the test's working directory that holds
// packages/envoy/go.mod: the checkout under go test, and the runfiles tree under Bazel.
func repositoryRootAbove(t *testing.T) string {
	t.Helper()
	here, err := os.Getwd()
	if err != nil {
		t.Fatalf("read the working directory: %v", err)
	}
	for directory := here; ; directory = filepath.Dir(directory) {
		if _, err := os.Stat(filepath.Join(directory, "packages", "envoy", "go.mod")); err == nil {
			return directory
		}
		if filepath.Dir(directory) == directory {
			t.Fatalf("no directory at or above %s holds packages/envoy/go.mod", here)
		}
	}
}

// typeMatcher reports whether a composite literal's type expression names one type.
type typeMatcher func(ast.Expr) bool

// typeNamed matches name of the package importPath as file refers to it: qualified by the name
// file imports it under, or bare where file is in that package itself (inPackage, and not its
// external test package, which imports it).
func typeNamed(file *ast.File, importPath, name string, inPackage bool) typeMatcher {
	bare := inPackage && !strings.HasSuffix(file.Name.Name, "_test")
	local := ""
	for _, spec := range file.Imports {
		if path, err := strconv.Unquote(spec.Path.Value); err == nil && path == importPath {
			local = filepath.Base(importPath)
			if spec.Name != nil {
				local = spec.Name.Name
			}
		}
	}
	return func(expr ast.Expr) bool {
		switch expr := expr.(type) {
		case *ast.Ident:
			return bare && expr.Name == name
		case *ast.SelectorExpr:
			qualifier, ok := expr.X.(*ast.Ident)
			return ok && local != "" && qualifier.Name == local && expr.Sel.Name == name
		}
		return false
	}
}

// identityLiterals finds the docs.Deps and processes.Instance literals of one file.
type identityLiterals struct {
	deps, instance typeMatcher
}

// literalKind is a type whose literals name an identity: the type's name and the field that does.
type literalKind struct{ name, field string }

var (
	depsKind     = literalKind{"docs.Deps", "ProcessID"}
	instanceKind = literalKind{"processes.Instance", "ID"}
)

// walk calls found with each literal of either type in file, its kind and whether it is the exempt
// shape: the literal argument of documentDeps(…).Origins.
func (l identityLiterals) walk(file *ast.File, found func(literal *ast.CompositeLit, kind literalKind, exempt bool)) {
	var parents []ast.Node
	ast.Inspect(file, func(node ast.Node) bool {
		if node == nil {
			parents = parents[:len(parents)-1]
			return true
		}
		if literal, ok := node.(*ast.CompositeLit); ok {
			if kind, ok := l.kindOf(literal.Type); ok {
				found(literal, kind, kind == depsKind && originsOfDocumentDeps(parents))
			}
			if kind, ok := l.elementKindOf(literal.Type); ok {
				for _, element := range literal.Elts {
					if value, ok := element.(*ast.KeyValueExpr); ok {
						element = value.Value
					}
					if unary, ok := element.(*ast.UnaryExpr); ok && unary.Op == token.AND {
						element = unary.X
					}
					if inner, ok := element.(*ast.CompositeLit); ok && inner.Type == nil {
						found(inner, kind, false)
					}
				}
			}
		}
		parents = append(parents, node)
		return true
	})
}

// kindOf is the kind of the type expr names, where it names docs.Deps or processes.Instance.
func (l identityLiterals) kindOf(expr ast.Expr) (literalKind, bool) {
	switch {
	case expr == nil:
		return literalKind{}, false
	case l.deps(expr):
		return depsKind, true
	case l.instance(expr):
		return instanceKind, true
	}
	return literalKind{}, false
}

// elementKindOf is kindOf of the elements of a slice, array or map type, through a pointer.
func (l identityLiterals) elementKindOf(expr ast.Expr) (literalKind, bool) {
	var element ast.Expr
	switch expr := expr.(type) {
	case *ast.ArrayType:
		element = expr.Elt
	case *ast.MapType:
		element = expr.Value
	default:
		return literalKind{}, false
	}
	if star, ok := element.(*ast.StarExpr); ok {
		element = star.X
	}
	return l.kindOf(element)
}

// originsOfDocumentDeps reports whether the literal parents ends at is an argument of a call of
// documentDeps whose result's Origins is read.
func originsOfDocumentDeps(parents []ast.Node) bool {
	if len(parents) < 2 {
		return false
	}
	call, ok := parents[len(parents)-1].(*ast.CallExpr)
	if !ok {
		return false
	}
	function, ok := call.Fun.(*ast.Ident)
	if !ok || function.Name != "documentDeps" {
		return false
	}
	selector, ok := parents[len(parents)-2].(*ast.SelectorExpr)
	return ok && selector.X == call && selector.Sel.Name == "Origins"
}

// setsField reports whether literal sets field by name.
func setsField(literal *ast.CompositeLit, field string) bool {
	for _, element := range literal.Elts {
		if value, ok := element.(*ast.KeyValueExpr); ok {
			if key, ok := value.Key.(*ast.Ident); ok && key.Name == field {
				return true
			}
		}
	}
	return false
}
