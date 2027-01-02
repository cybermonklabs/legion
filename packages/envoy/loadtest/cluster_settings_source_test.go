package main

import (
	"go/ast"
	"go/token"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/gosource"
)

var envExpansions = map[string][]string{
	"nats.env":                           {"natsTokenCredential", "natsSeedEnv"},
	"brokerEnv":                          {"dispatchBroker.pod"},
	"withEventStore":                     {"dispatchEventStoreEnv"},
	"s.connectionBudgets[...].appendEnv": {"dispatchConnectionBudget.appendEnv"},
	"dispatchRoleEnv":                    {"dispatchRoleEnv", "dispatchConnectionBudget.appendEnv"},
}

var envMakers = []string{"valueEnv", "secretEnv", "secretListEnv"}

type infraCode struct {
	t    *testing.T
	fset *token.FileSet
	pkgs map[string][]*ast.File
}

func (c *infraCode) dirOf(importPath string) string {
	if rest, ok := strings.CutPrefix(importPath, "github.com/sjawhar/envoy/"); ok {
		return filepath.Join("..", rest)
	}
	c.t.Fatalf("the constant's package %s is outside this module", importPath)
	return ""
}

func (c *infraCode) pkg(dir string) []*ast.File {
	if files, ok := c.pkgs[dir]; ok {
		return files
	}
	files, err := gosource.ParseDir(c.fset, dir, gosource.AllNonTest)
	if err != nil || len(files) == 0 {
		c.t.Fatalf("no Go in %s: %v", dir, err)
	}
	c.pkgs[dir] = files
	return files
}

func (c *infraCode) str(expr ast.Expr, file *ast.File, dir string) string {
	switch e := expr.(type) {
	case *ast.BasicLit:
		s, err := strconv.Unquote(e.Value)
		if err != nil {
			c.t.Fatal(err)
		}
		return s
	case *ast.Ident:
		return c.constant(dir, e.Name)
	case *ast.SelectorExpr:
		if x, ok := e.X.(*ast.Ident); ok {
			for _, spec := range file.Imports {
				path, _ := strconv.Unquote(spec.Path.Value)
				if (spec.Name != nil && spec.Name.Name == x.Name) || (spec.Name == nil && filepath.Base(path) == x.Name) {
					return c.constant(c.dirOf(path), e.Sel.Name)
				}
			}
		}
	}
	c.t.Fatalf("a setting's name at %s is no constant this test reads", c.fset.Position(expr.Pos()))
	return ""
}

func (c *infraCode) constant(dir, name string) string {
	for _, file := range c.pkg(dir) {
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.CONST {
				continue
			}
			for _, spec := range gen.Specs {
				vs := spec.(*ast.ValueSpec)
				for i, n := range vs.Names {
					if n.Name == name && i < len(vs.Values) {
						return c.str(vs.Values[i], file, dir)
					}
				}
			}
		}
	}
	c.t.Fatalf("no constant %s in %s", name, dir)
	return ""
}

func (c *infraCode) spec(dir, name string) (ast.Spec, *ast.File) {
	for _, file := range c.pkg(dir) {
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok {
				continue
			}
			for _, spec := range gen.Specs {
				switch spec := spec.(type) {
				case *ast.TypeSpec:
					if spec.Name.Name == name {
						return spec, file
					}
				case *ast.ValueSpec:
					if len(spec.Names) == 1 && spec.Names[0].Name == name && len(spec.Values) == 1 {
						return spec, file
					}
				}
			}
		}
	}
	c.t.Fatalf("no declaration of %s in %s", name, dir)
	return nil, nil
}

func (c *infraCode) rows(dir, variable string) (*ast.CompositeLit, *ast.File) {
	spec, file := c.spec(dir, variable)
	if value, ok := spec.(*ast.ValueSpec); ok {
		if rows, ok := value.Values[0].(*ast.CompositeLit); ok {
			return rows, file
		}
	}
	c.t.Fatalf("%s in %s holds no literal list of rows", variable, dir)
	return nil, nil
}

func (c *infraCode) poolSettings(dir string, into map[string]bool) {
	spec, _ := c.spec(dir, "dispatchPoolRow")
	column, at := -1, 0
	for _, field := range spec.(*ast.TypeSpec).Type.(*ast.StructType).Fields.List {
		for _, name := range field.Names {
			if name.Name == "setting" {
				column = at
			}
			at++
		}
	}
	if column < 0 {
		c.t.Fatalf("dispatchPoolRow in %s has no field setting, the name production's render gives a pool's size", dir)
	}
	table, file := c.rows(dir, "dispatchPoolTable")
	for _, row := range table.Elts {
		if name := c.str(row.(*ast.CompositeLit).Elts[column], file, dir); name != "" {
			into[name] = true
		}
	}
}

func (c *infraCode) names(expr ast.Expr, file *ast.File, dir string, into map[string]bool) {
	switch e := expr.(type) {
	case *ast.UnaryExpr:
		c.names(e.X, file, dir, into)
	case *ast.CallExpr:
		if fn, ok := e.Fun.(*ast.Ident); ok && slices.Contains(envMakers, fn.Name) {
			if exprName(e.Args[0]) == "row.setting" {
				c.poolSettings(dir, into)
				return
			}
			into[c.str(e.Args[0], file, dir)] = true
			return
		}
		c.expand(exprName(e), e.Pos(), dir, into)
	case *ast.CompositeLit:
		for _, elt := range e.Elts {
			if kv, ok := elt.(*ast.KeyValueExpr); ok {
				if key, ok := kv.Key.(*ast.Ident); ok && key.Name == "Name" {
					if call, ok := kv.Value.(*ast.CallExpr); ok && len(call.Args) == 1 {
						into[c.str(call.Args[0], file, dir)] = true
						return
					}
				}
			}
		}
		c.t.Errorf("production's app env takes an EnvVarArgs at %s whose Name this test does not read", c.fset.Position(e.Pos()))
	default:
		c.expand(exprName(expr), expr.Pos(), dir, into)
	}
}

func (c *infraCode) expand(text string, pos token.Pos, dir string, into map[string]bool) {
	funcs, ok := envExpansions[text]
	if !ok {
		c.t.Errorf("production's app env takes %s at %s, whose settings this test does not read: name the functions that make it in envExpansions", text, c.fset.Position(pos))
		return
	}
	for _, name := range funcs {
		fn, fnFile := c.function(dir, name)
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.CallExpr:
				if id, ok := n.Fun.(*ast.Ident); ok && slices.Contains(envMakers, id.Name) {
					c.names(n, fnFile, dir, into)
					return false
				}
			case *ast.CompositeLit:
				if sel, ok := n.Type.(*ast.SelectorExpr); ok && sel.Sel.Name == "EnvVarArgs" {
					c.names(n, fnFile, dir, into)
					return false
				}
			}
			return true
		})
	}
}

func (c *infraCode) function(dir, name string) (*ast.FuncDecl, *ast.File) {
	recv, method, isMethod := strings.Cut(name, ".")
	for _, file := range c.pkg(dir) {
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			if !isMethod && fn.Recv == nil && fn.Name.Name == name {
				return fn, file
			}
			if isMethod && fn.Recv != nil && fn.Name.Name == method && exprName(fn.Recv.List[0].Type) == recv {
				return fn, file
			}
		}
	}
	c.t.Fatalf("no function %s in %s", name, dir)
	return nil, nil
}

func exprName(expr ast.Expr) string {
	switch e := expr.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.SelectorExpr:
		return exprName(e.X) + "." + e.Sel.Name
	case *ast.StarExpr:
		return exprName(e.X)
	case *ast.IndexExpr:
		return exprName(e.X) + "[...]"
	case *ast.CallExpr:
		return exprName(e.Fun) + "(...)"
	}
	return "an expression"
}

func takesAppEnv(call *ast.CallExpr) bool {
	return slices.ContainsFunc(call.Args, func(arg ast.Expr) bool {
		inner, ok := arg.(*ast.CallExpr)
		return exprName(arg) == "appEnv" || ok && takesAppEnv(inner)
	})
}

func productionDispatchSettings(t *testing.T) map[string]bool {
	c := &infraCode{t: t, fset: token.NewFileSet(), pkgs: map[string][]*ast.File{}}
	dir := filepath.Join("..", "infra", "gcp")
	settings := map[string]bool{}
	found := false
	for _, file := range c.pkg(dir) {
		ast.Inspect(file, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok && takesAppEnv(call) {
				if made := exprName(call.Fun); made != "append" && made != "len" {
					c.expand(made, call.Pos(), dir, settings)
				}
			}
			assign, ok := n.(*ast.AssignStmt)
			if !ok || len(assign.Lhs) != 1 || len(assign.Rhs) != 1 {
				return true
			}
			if id, ok := assign.Lhs[0].(*ast.Ident); !ok || id.Name != "appEnv" {
				return true
			}
			found = true
			switch rhs := assign.Rhs[0].(type) {
			case *ast.CompositeLit:
				for _, elt := range rhs.Elts {
					c.names(elt, file, dir, settings)
				}
			case *ast.CallExpr:
				if fn, ok := rhs.Fun.(*ast.Ident); ok && fn.Name == "append" {
					for _, arg := range rhs.Args[1:] {
						c.names(arg, file, dir, settings)
					}
				}
			}
			return true
		})
	}
	if !found {
		t.Fatal("infra/gcp builds no appEnv, the app container's env this test reads")
	}
	return settings
}

func serverSettings(t *testing.T) map[string]bool {
	c := &infraCode{t: t, fset: token.NewFileSet(), pkgs: map[string][]*ast.File{}}
	dir := filepath.Join("..", "cmd", "dispatch")
	settings := map[string]bool{}
	for _, file := range c.pkg(dir) {
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || exprName(call.Fun) != "declareSettingGroup" {
				return true
			}
			group, ok := call.Args[0].(*ast.CompositeLit)
			if !ok {
				t.Fatalf("declareSettingGroup at %s takes no settingGroup literal, whose rows this test reads", c.fset.Position(call.Pos()))
			}
			for _, field := range group.Elts {
				kv, ok := field.(*ast.KeyValueExpr)
				if !ok || exprName(kv.Key) != "Settings" {
					continue
				}
				rows, file := kv.Value, file
				if name, ok := rows.(*ast.Ident); ok {
					rows, file = c.rows(dir, name.Name)
				}
				list, ok := rows.(*ast.CompositeLit)
				if !ok {
					t.Fatalf("the settings group at %s holds no literal list of rows", c.fset.Position(kv.Pos()))
				}
				for _, row := range list.Elts {
					name, withFile := "", false
					for _, element := range row.(*ast.CompositeLit).Elts {
						kv := element.(*ast.KeyValueExpr)
						switch exprName(kv.Key) {
						case "Name":
							name = c.str(kv.Value, file, dir)
						case "File":
							withFile = exprName(kv.Value) == "true"
						}
					}
					if name == "" {
						t.Fatalf("the setting row at %s names no setting", c.fset.Position(row.Pos()))
					}
					settings[name] = true
					if withFile {
						settings[name+"_FILE"] = true
					}
				}
			}
			return false
		})
	}
	if len(settings) == 0 {
		t.Fatalf("read no setting row in %s", dir)
	}
	return settings
}
