package main

import (
	"errors"
	"fmt"
	"go/ast"
	"go/format"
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
	if name != "writeHandlerError" {
		writer, _ := scope.Lookup(name).(*types.Func)
		return writer
	}
	server, ok := scope.Lookup("server").(*types.TypeName)
	if !ok {
		return nil
	}
	method, _, _ := types.LookupFieldOrMethod(server.Type(), true, f.p.types, name)
	writer, _ := method.(*types.Func)
	return writer
}
