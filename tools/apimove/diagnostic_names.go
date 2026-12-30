package main

import (
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

var issueDependencyOwner = regexp.MustCompile(`(?m)("[[:alpha:]_][[:alnum:]_]*")},$`)

func (rw *rewriter) rewriteIssueDependencyLabelNames(root string, out fileChanges) error {
	path := filepath.Join(root, "tests", "issues", "issue_relations_test.go")
	src, err := externalSource(path, out)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	const header = `for _, route := range []struct{ method, path, owner string }{`
	const expectation = `route.owner + ".labels of type []string"`
	const translatedHeader = `for _, route := range []struct{ method, path, owner, decodedOwner string }{`
	const translatedExpectation = `route.decodedOwner + ".labels of type []string"`
	before, tail, found := strings.Cut(string(src), header)
	alreadyTranslated := !found
	expected := expectation
	if alreadyTranslated {
		before, tail, found = strings.Cut(string(src), translatedHeader)
		expected = translatedExpectation
	}
	rows, after, closed := strings.Cut(tail, "\n\t} {")
	if !found || !closed || strings.Count(after, expected) != 2 {
		return fmt.Errorf("%s: expected the issue dependency route table and its two labels diagnostics", path)
	}
	matching := issueDependencyOwner.FindAllStringSubmatchIndex(rows, -1)
	if len(matching) == 0 || len(matching) != strings.Count(strings.TrimSpace(rows), "\n")+1 {
		return fmt.Errorf("%s: expected a Go type name at the end of each issue dependency route row", path)
	}
	var table strings.Builder
	end := 0
	changed := false
	for _, match := range matching {
		name, _ := strconv.Unquote(rows[match[2]:match[3]])
		obj, ok := rw.p.types.Scope().Lookup(name).(*types.TypeName)
		final := name
		if ok {
			final = rw.renamed(obj)
		} else if !alreadyTranslated {
			return fmt.Errorf("%s: no request body type named %s", path, name)
		}
		changed = changed || final != name
		if alreadyTranslated {
			table.WriteString(rows[end:match[2]])
		} else {
			table.WriteString(rows[end:match[3]])
			table.WriteString(", ")
		}
		table.WriteString(strconv.Quote(final))
		end = match[3]
	}
	if !changed {
		return nil
	}
	table.WriteString(rows[end:])
	after = strings.ReplaceAll(after, expectation, translatedExpectation)
	updated, err := format.Source([]byte(before + translatedHeader + table.String() + "\n\t} {" + after))
	if err != nil {
		return fmt.Errorf("format translated diagnostics in %s: %w", path, err)
	}
	out[path] = updated
	return nil
}

func (rw *rewriter) rewriteRoutePolicyFields(root string, out fileChanges) error {
	route, ok := rw.p.types.Scope().Lookup("apiRoute").(*types.TypeName)
	if !ok || rw.dest[rw.p.declOf(route)] != "core" {
		return nil
	}
	path := filepath.Join(root, "tests", "rest", "policy_hooks_test.go")
	src, err := externalSource(path, out)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, src, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return err
	}
	maps := routePolicyMaps(file)
	changed := false
	seen := map[string]bool{}
	for _, mapName := range []string{"compared", "excluded"} {
		fields := maps[mapName]
		if fields == nil || len(fields.Elts) == 0 {
			return fmt.Errorf("%s: expected the route policy %s map", path, mapName)
		}
		for _, entry := range fields.Elts {
			pair, ok := entry.(*ast.KeyValueExpr)
			if !ok {
				return fmt.Errorf("%s: expected a route policy map entry", fset.Position(entry.Pos()))
			}
			key, ok := pair.Key.(*ast.BasicLit)
			if !ok || key.Kind != token.STRING {
				return fmt.Errorf("%s: expected a route field name", fset.Position(pair.Key.Pos()))
			}
			name, err := strconv.Unquote(key.Value)
			if err != nil {
				return fmt.Errorf("%s: read route field name: %w", fset.Position(key.Pos()), err)
			}
			field, _, _ := types.LookupFieldOrMethod(route.Type(), false, rw.p.types, name)
			if !isField(field) {
				return fmt.Errorf("%s: no apiRoute field named %s", fset.Position(key.Pos()), name)
			}
			final := rw.renamed(field)
			if seen[final] {
				return fmt.Errorf("%s: route policy classifies %s twice", fset.Position(key.Pos()), final)
			}
			seen[final] = true
			if final != name {
				key.Value = strconv.Quote(final)
				changed = true
			}
		}
	}
	if changed {
		var updated bytes.Buffer
		if err := format.Node(&updated, fset, file); err != nil {
			return fmt.Errorf("format route policy fields in %s: %w", path, err)
		}
		out[path] = updated.Bytes()
	}
	return nil
}

func routePolicyMaps(file *ast.File) map[string]*ast.CompositeLit {
	fields := map[string]*ast.CompositeLit{}
	for _, declaration := range file.Decls {
		test, ok := declaration.(*ast.FuncDecl)
		if !ok || test.Name.Name != "TestARowsPolicyKeepsEachGate" || test.Body == nil {
			continue
		}
		for _, statement := range test.Body.List {
			assignment, ok := statement.(*ast.AssignStmt)
			if !ok || len(assignment.Lhs) != 1 || len(assignment.Rhs) != 1 {
				continue
			}
			name, ok := assignment.Lhs[0].(*ast.Ident)
			if ok && (name.Name == "compared" || name.Name == "excluded") {
				fields[name.Name], _ = assignment.Rhs[0].(*ast.CompositeLit)
			}
		}
	}
	return fields
}

func (f *fragmentRewrite) rewriteRefusalSiteNames() {
	if f.pkg != "core" || f.d.recv != "" || f.d.name() != "refusalSite" {
		return
	}
	ast.Inspect(f.d.node, func(node ast.Node) bool {
		stmt, ok := node.(*ast.SwitchStmt)
		if !ok {
			return true
		}
		tag, ok := stmt.Tag.(*ast.SliceExpr)
		if !ok {
			return true
		}
		field, ok := tag.X.(*ast.SelectorExpr)
		if !ok || field.Sel.Name != "Function" {
			return true
		}
		for _, item := range stmt.Body.List {
			for _, expr := range item.(*ast.CaseClause).List {
				lit, ok := expr.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					continue
				}
				name, err := strconv.Unquote(lit.Value)
				if err != nil {
					continue
				}
				writer := f.refusalWriter(name)
				if writer == nil {
					continue
				}
				if renamed := f.renamed(writer); renamed != name {
					f.edit(lit.Pos(), lit.End(), strconv.Quote(renamed))
				}
			}
		}
		return true
	})
}

func (f *fragmentRewrite) refusalWriter(name string) *types.Func {
	scope := f.p.types.Scope()
	if name != "writeHandlerError" && name != "WriteHandlerError" {
		writer, _ := scope.Lookup(name).(*types.Func)
		return writer
	}
	server, ok := scope.Lookup(f.p.serverName()).(*types.TypeName)
	if !ok {
		return nil
	}
	method, _, _ := types.LookupFieldOrMethod(server.Type(), true, f.p.types, name)
	writer, _ := method.(*types.Func)
	return writer
}
