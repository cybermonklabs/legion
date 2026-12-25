package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/gosource"
)

type apiDeclaration struct {
	method   string
	patterns []string
	handler  string
	idKind   string
	at       string
}

type apiSource struct {
	declarations []apiDeclaration
	calls        map[string]map[string]bool
	modifiers    map[string]string
}

const apiPackageDir = "../internal/dispatch/api"

var theAPISource = sync.OnceValues(readAPISource)

func readAPISource() (apiSource, error) {
	fset := token.NewFileSet()
	files, err := gosource.ParseDir(fset, apiPackageDir, gosource.AllNonTest)
	if err != nil {
		return apiSource{}, err
	}
	values := map[string]ast.Expr{}
	funcs := map[string]*ast.FuncDecl{}
	src := apiSource{calls: map[string]map[string]bool{}, modifiers: map[string]string{}}
	for _, file := range files {
		for _, decl := range file.Decls {
			switch decl := decl.(type) {
			case *ast.GenDecl:
				for _, spec := range decl.Specs {
					switch spec := spec.(type) {
					case *ast.ValueSpec:
						for i, name := range spec.Names {
							if i < len(spec.Values) {
								values[name.Name] = spec.Values[i]
							}
						}
					case *ast.TypeSpec:
						readQueryModifiers(spec, src.modifiers)
					}
				}
			case *ast.FuncDecl:
				receiver := serverReceiver(decl)
				if receiver == "" {
					funcs[decl.Name.Name] = decl
					continue
				}
				called := map[string]bool{}
				ast.Inspect(decl.Body, func(node ast.Node) bool {
					if call, ok := node.(*ast.CallExpr); ok {
						if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
							if x, ok := sel.X.(*ast.Ident); ok && x.Name == receiver {
								called[sel.Sel.Name] = true
							}
						}
					}
					return true
				})
				src.calls[decl.Name.Name] = called
			}
		}
	}
	read := apiReader{values: values, funcs: funcs}
	if asOf := read.str(values["asOfParameter"]); asOf != "" {
		src.modifiers[asOf] = "reads at a past time (asOfParameter)"
	}
	for _, file := range files {
		ast.Inspect(file, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok || len(call.Args) != 1 {
				return true
			}
			fun, ok := call.Fun.(*ast.Ident)
			if !ok {
				return true
			}
			var lit *ast.CompositeLit
			versions := []string{""}
			switch fun.Name {
			case "declareRoute":
				lit, _ = call.Args[0].(*ast.CompositeLit)
			case "declareRow":
				fn, _ := call.Args[0].(*ast.FuncLit)
				if fn == nil {
					return true
				}
				ast.Inspect(fn.Body, func(node ast.Node) bool {
					if ret, ok := node.(*ast.ReturnStmt); ok && len(ret.Results) == 1 {
						if c, ok := ret.Results[0].(*ast.CompositeLit); ok && isIdent(c.Type, "routeRow") {
							lit = c
						}
					}
					return lit == nil
				})
				versions = []string{"/api/v1", "/api/v2"}
			default:
				return true
			}
			if lit == nil {
				return true
			}
			decl := apiDeclaration{at: fset.Position(call.Pos()).String()}
			var pattern string
			for _, elt := range lit.Elts {
				kv, ok := elt.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				switch key, _ := kv.Key.(*ast.Ident); {
				case key == nil:
				case key.Name == "Method":
					decl.method = read.method(kv.Value)
				case key.Name == "Pattern":
					pattern = read.str(kv.Value)
				case key.Name == "Handler":
					decl.handler = handlerName(kv.Value)
				case key.Name == "ID" || key.Name == "IDs":
					decl.idKind = read.idKind(kv.Value)
				case key.Name == "Versions" && isIdent(kv.Value, "onlyV2"):
					versions = []string{"/api/v2"}
				}
			}
			for _, prefix := range versions {
				decl.patterns = append(decl.patterns, prefix+pattern)
			}
			src.declarations = append(src.declarations, decl)
			return true
		})
	}
	return src, nil
}

func serverReceiver(decl *ast.FuncDecl) string {
	if decl.Recv == nil || len(decl.Recv.List) != 1 || len(decl.Recv.List[0].Names) != 1 {
		return ""
	}
	if star, ok := decl.Recv.List[0].Type.(*ast.StarExpr); ok && isIdent(star.X, "server") {
		return decl.Recv.List[0].Names[0].Name
	}
	return ""
}

func readQueryModifiers(spec *ast.TypeSpec, modifiers map[string]string) {
	structure, ok := spec.Type.(*ast.StructType)
	if !ok {
		return
	}
	for _, field := range structure.Fields.List {
		if field.Tag == nil {
			continue
		}
		tag, err := strconv.Unquote(field.Tag.Value)
		if err != nil {
			continue
		}
		key, _, _ := strings.Cut(reflect.StructTag(tag).Get("query"), ",")
		switch {
		case key == "":
		case spec.Name.Name == "pageQuery":
			modifiers[key] = "pages a list (pageQuery)"
		case isIdent(field.Type, "querySort"):
			modifiers[key] = "orders a list (querySort)"
		}
	}
}

func serverQueryModifiers(t *testing.T) map[string]string {
	t.Helper()
	src, err := theAPISource()
	if err != nil {
		t.Fatalf("read the api package's source: %v", err)
	}
	if len(src.modifiers) < 4 {
		t.Fatalf("UNKNOWN: read %v as the server's page, order and cut keys, fewer than its limit, offset, sort and as_of", src.modifiers)
	}
	return src.modifiers
}

func isIdent(expr ast.Expr, name string) bool {
	ident, ok := expr.(*ast.Ident)
	return ok && ident.Name == name
}

func handlerName(expr ast.Expr) string {
	if sel, ok := expr.(*ast.SelectorExpr); ok {
		return sel.Sel.Name
	}
	return ""
}

type apiReader struct {
	values map[string]ast.Expr
	funcs  map[string]*ast.FuncDecl
}

func (read apiReader) str(expr ast.Expr) string {
	switch expr := expr.(type) {
	case *ast.BasicLit:
		if s, err := strconv.Unquote(expr.Value); err == nil {
			return s
		}
	case *ast.Ident:
		if value, ok := read.values[expr.Name]; ok {
			return read.str(value)
		}
	case *ast.BinaryExpr:
		if expr.Op == token.ADD {
			return read.str(expr.X) + read.str(expr.Y)
		}
	case *ast.ParenExpr:
		return read.str(expr.X)
	}
	return ""
}

func (read apiReader) method(expr ast.Expr) string {
	if sel, ok := expr.(*ast.SelectorExpr); ok && isIdent(sel.X, "http") {
		return strings.ToUpper(strings.TrimPrefix(sel.Sel.Name, "Method"))
	}
	return read.str(expr)
}

func (read apiReader) idKind(expr ast.Expr) string {
	switch expr := expr.(type) {
	case *ast.UnaryExpr:
		return read.idKind(expr.X)
	case *ast.CompositeLit:
		for _, elt := range expr.Elts {
			if kv, ok := elt.(*ast.KeyValueExpr); ok && isIdent(kv.Key, "Kind") {
				return read.str(kv.Value)
			}
		}
	case *ast.Ident:
		if value, ok := read.values[expr.Name]; ok {
			return read.idKind(value)
		}
	case *ast.CallExpr:
		if fun, ok := expr.Fun.(*ast.Ident); ok {
			if decl := read.funcs[fun.Name]; decl != nil && decl.Body != nil {
				for _, stmt := range decl.Body.List {
					if ret, ok := stmt.(*ast.ReturnStmt); ok && len(ret.Results) == 1 {
						return read.idKind(ret.Results[0])
					}
				}
			}
		}
	}
	return ""
}

func serverDeclarations(t *testing.T) map[string]apiDeclaration {
	t.Helper()
	src, err := theAPISource()
	if err != nil {
		t.Fatalf("read the api package's source: %v", err)
	}
	out := map[string]apiDeclaration{}
	for _, decl := range src.declarations {
		for _, pattern := range decl.patterns {
			name := decl.method + " " + pattern
			if _, twice := out[name]; twice {
				t.Fatalf("UNKNOWN: %s is declared twice in the api package's source (%s): the reading is wrong", name, decl.at)
			}
			out[name] = decl
		}
	}
	tabled := map[string]bool{}
	var buf bytes.Buffer
	if err := dispatchapi.WriteRouteIndex(&buf, 1); err != nil {
		t.Fatal(err)
	}
	var v1 struct {
		Routes []struct{ Method, Path string } `json:"routes"`
	}
	if err := json.Unmarshal(buf.Bytes(), &v1); err != nil {
		t.Fatal(err)
	}
	for _, route := range v1.Routes {
		tabled[route.Method+" "+route.Path] = true
	}
	buf.Reset()
	if err := dispatchapi.WriteRouteIndex(&buf, 2); err != nil {
		t.Fatal(err)
	}
	var v2 struct {
		Items []struct{ Method, Path string } `json:"items"`
	}
	if err := json.Unmarshal(buf.Bytes(), &v2); err != nil {
		t.Fatal(err)
	}
	for _, route := range v2.Items {
		tabled[route.Method+" "+route.Path] = true
	}
	if len(tabled) < 400 {
		t.Fatalf("UNKNOWN: the server's route indexes list %d routes", len(tabled))
	}
	for name := range tabled {
		if _, read := out[name]; !read {
			t.Fatalf("UNKNOWN: the server serves %s, and the reading of the api package's source finds no declaration of it", name)
		}
	}
	return out
}

type goPackage struct {
	fset   *token.FileSet
	files  []*ast.File
	consts map[string]string
}

func readGoPackage(t *testing.T, dir string) goPackage {
	t.Helper()
	pkg := goPackage{fset: token.NewFileSet(), consts: map[string]string{}}
	files, err := gosource.ParseDir(pkg.fset, dir, gosource.AllNonTest)
	if err != nil || len(files) == 0 {
		t.Fatalf("no Go in %s: %v", dir, err)
	}
	pkg.files = files
	for _, file := range files {
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.CONST {
				continue
			}
			for _, spec := range gen.Specs {
				vs := spec.(*ast.ValueSpec)
				for i, name := range vs.Names {
					if i < len(vs.Values) {
						if lit, ok := vs.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
							pkg.consts[name.Name], _ = strconv.Unquote(lit.Value)
						}
					}
				}
			}
		}
	}
	return pkg
}

var timeUnits = map[string]time.Duration{"Nanosecond": time.Nanosecond, "Microsecond": time.Microsecond, "Millisecond": time.Millisecond,
	"Second": time.Second, "Minute": time.Minute, "Hour": time.Hour}

func serverDuration(ref string) (time.Duration, error) {
	cut := strings.LastIndex(ref, ".")
	if cut < 0 {
		return 0, fmt.Errorf("%q names no package and constant", ref)
	}
	dir, name := filepath.Join("..", ref[:cut]), ref[cut+1:]
	files, err := gosource.ParseDir(token.NewFileSet(), dir, gosource.AllNonTest)
	if err != nil {
		return 0, err
	}
	consts := map[string]ast.Expr{}
	for _, file := range files {
		for _, decl := range file.Decls {
			if gen, ok := decl.(*ast.GenDecl); ok && gen.Tok == token.CONST {
				for _, spec := range gen.Specs {
					for i, id := range spec.(*ast.ValueSpec).Names {
						if values := spec.(*ast.ValueSpec).Values; i < len(values) {
							consts[id.Name] = values[i]
						}
					}
				}
			}
		}
	}
	var eval func(expr ast.Expr, seen []string) (constant.Value, error)
	eval = func(expr ast.Expr, seen []string) (constant.Value, error) {
		switch e := expr.(type) {
		case *ast.BasicLit:
			return constant.MakeFromLiteral(e.Value, e.Kind, 0), nil
		case *ast.ParenExpr:
			return eval(e.X, seen)
		case *ast.Ident:
			value, ok := consts[e.Name]
			if !ok || slices.Contains(seen, e.Name) {
				return nil, fmt.Errorf("%s declares no constant %s with a value", dir, e.Name)
			}
			return eval(value, append(seen, e.Name))
		case *ast.SelectorExpr:
			if pkg, ok := e.X.(*ast.Ident); ok && pkg.Name == "time" {
				if unit, ok := timeUnits[e.Sel.Name]; ok {
					return constant.MakeInt64(int64(unit)), nil
				}
			}
		case *ast.CallExpr:
			if sel, ok := e.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Duration" && len(e.Args) == 1 {
				return eval(e.Args[0], seen)
			}
		case *ast.UnaryExpr:
			x, err := eval(e.X, seen)
			if err != nil {
				return nil, err
			}
			return constant.UnaryOp(e.Op, x, 0), nil
		case *ast.BinaryExpr:
			x, err := eval(e.X, seen)
			if err != nil {
				return nil, err
			}
			y, err := eval(e.Y, seen)
			if err != nil {
				return nil, err
			}
			return constant.BinaryOp(x, e.Op, y), nil
		}
		return nil, fmt.Errorf("%s: %s is written as %T, which this reading does not evaluate", ref, name, expr)
	}
	value, err := eval(&ast.Ident{Name: name}, nil)
	if err != nil {
		return 0, err
	}
	nanos, exact := constant.Int64Val(constant.ToInt(value))
	if !exact {
		return 0, fmt.Errorf("%s is %s, no whole number of nanoseconds", ref, value)
	}
	return time.Duration(nanos), nil
}
