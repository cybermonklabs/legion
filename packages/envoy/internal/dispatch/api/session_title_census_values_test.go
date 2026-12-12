//go:build !race

package api

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/sourcetest"
)

// titleCensusObjectType reads only the type information the shared moduleImporter already holds.
// Selections retain promoted fields and pointer receivers; Uses resolves renamed imports.
func titleCensusObjectType(info *types.Info, expression ast.Expr) types.Type {
	switch expression := ast.Unparen(expression).(type) {
	case *ast.Ident:
		if object := info.Uses[expression]; object != nil {
			return object.Type()
		}
	case *ast.SelectorExpr:
		if selection := info.Selections[expression]; selection != nil {
			return selection.Type()
		}
		if object := info.Uses[expression.Sel]; object != nil {
			return object.Type()
		}
	case *ast.StarExpr:
		if pointer, ok := titleCensusObjectType(info, expression.X).(*types.Pointer); ok {
			return pointer.Elem()
		}
	case *ast.IndexExpr:
		return titleCensusObjectType(info, expression.X)
	case *ast.IndexListExpr:
		return titleCensusObjectType(info, expression.X)
	}
	return nil
}

// titleCensusWholeValues finds a title-carrying value passed whole into an interface parameter.
// This includes json.Marshal, Encoder.Encode, WriteJSON and wrappers taking any, even where no
// response struct declares a holding field. It also lists decoders and reflection calls, with
// non-answer reasons. A selected string such as session.SessionID is not a whole session.
func titleCensusWholeValues(graph *lockGraph, seeds titleCensusSeeds, source sourcetest.Source, file string) []titleCensusSite {
	var values func(ast.Expr) []string
	values = func(expression ast.Expr) []string {
		switch expression := ast.Unparen(expression).(type) {
		case *ast.UnaryExpr:
			return values(expression.X)
		case *ast.StarExpr:
			return values(expression.X)
		case *ast.IndexExpr:
			return values(expression.X)
		case *ast.SliceExpr:
			return values(expression.X)
		case *ast.CallExpr:
			signature, _ := titleCensusObjectType(graph.info, expression.Fun).(*types.Signature)
			if signature == nil || signature.TypeParams().Len() > 0 {
				// Generic wrappers (pageOf(rows, ...)) preserve their argument's title. A builtin
				// such as len does not. Type conversions, including any(session), do preserve it.
				if ident, ok := expression.Fun.(*ast.Ident); ok {
					if _, builtin := graph.info.Uses[ident].(*types.Builtin); builtin {
						return nil
					}
				}
				var found []string
				for _, argument := range expression.Args {
					found = append(found, values(argument)...)
				}
				return found
			}
			if signature.Results().Len() == 1 {
				if label, holds := titleCensusCarrier(signature.Results().At(0).Type(), seeds); holds {
					return []string{label}
				}
			}
			return nil
		case *ast.CompositeLit:
			var element func(ast.Expr) types.Type
			element = func(expression ast.Expr) types.Type {
				if array, ok := expression.(*ast.ArrayType); ok {
					if item := element(array.Elt); item != nil {
						return types.NewSlice(item)
					}
					return nil
				}
				return titleCensusObjectType(graph.info, expression)
			}
			if held := element(expression.Type); held != nil {
				if label, carries := titleCensusCarrier(held, seeds); carries {
					return []string{label}
				}
			}
			return nil
		default:
			if held := titleCensusObjectType(graph.info, expression); held != nil {
				if label, carries := titleCensusCarrier(held, seeds); carries {
					return []string{label}
				}
			}
		}
		return nil
	}
	var sites []titleCensusSite
	counts := map[string]int{}
	titleCensusEachDeclaration(source.File, func(node ast.Node, where string) {
		ast.Inspect(node, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			signature, ok := titleCensusObjectType(graph.info, call.Fun).(*types.Signature)
			if !ok || signature.Params().Len() == 0 {
				return true
			}
			var passed []string
			for index, argument := range call.Args {
				parameter := index
				if parameter >= signature.Params().Len() {
					if !signature.Variadic() {
						continue
					}
					parameter = signature.Params().Len() - 1
				}
				held := signature.Params().At(parameter).Type()
				if signature.Variadic() && parameter == signature.Params().Len()-1 {
					if call.Ellipsis.IsValid() {
						continue
					}
					held = held.(*types.Slice).Elem()
				}
				if _, generic := held.(*types.TypeParam); !generic && types.IsInterface(held) {
					passed = append(passed, values(argument)...)
				}
			}
			slices.Sort(passed)
			for _, label := range slices.Compact(passed) {
				kind := "passes " + label
				counts[where+" "+kind]++
				sites = append(sites, titleCensusSite{file: file, where: where, kind: kind,
					ordinal: counts[where+" "+kind], line: source.Positions.Position(call.Pos()).Line, server: true})
			}
			return true
		})
	})
	return sites
}

// titleCensusSQLStatements splits at statement terminators in SQL code, not in quoted strings,
// identifiers or dollar-quoted function bodies. A CREATE FUNCTION is one declaration, including
// its body. sqlSpans is the package's existing PostgreSQL lexer; comments cannot fabricate reads.
func titleCensusSQLStatements(text string) []string {
	var statements []string
	var statement strings.Builder
	flush := func() {
		if text := strings.TrimSpace(statement.String()); text != "" {
			statements = append(statements, sourcetest.SQLWhitespace.ReplaceAllString(strings.ToLower(text), " "))
		}
		statement.Reset()
	}
	for span := range sqlSpans(text) {
		switch span.kind {
		case sqlLineComment, sqlBlockComment:
			statement.WriteByte(' ')
		case sqlCodeSpan:
			parts := strings.Split(span.text, ";")
			for index, part := range parts {
				if index > 0 {
					flush()
				}
				statement.WriteString(part)
			}
		default:
			statement.WriteString(span.text)
		}
	}
	flush()
	return statements
}

// titleCensusRuntimeCounts follows the benchmark's explicit existingTables(list) -> held ->
// range table -> "select count(*) from "+table path. It is deliberately source-specific: the
// table list is an AST declaration, and the loop variable is matched by parser object identity,
// not its spelling. It reads no title value, but still is a real session_titles reader.
func titleCensusRuntimeCounts(source sourcetest.Source, file string, server bool) []titleCensusSite {
	var sites []titleCensusSite
	titleCensusEachDeclaration(source.File, func(node ast.Node, where string) {
		lists := map[*ast.Object]bool{}
		ast.Inspect(node, func(node ast.Node) bool {
			assignment, ok := node.(*ast.AssignStmt)
			if !ok || len(assignment.Rhs) != 1 || len(assignment.Lhs) == 0 {
				return true
			}
			call, ok := assignment.Rhs[0].(*ast.CallExpr)
			if !ok || len(call.Args) == 0 {
				return true
			}
			name, ok := call.Fun.(*ast.Ident)
			if !ok || name.Name != "existingTables" {
				return true
			}
			list, ok := call.Args[len(call.Args)-1].(*ast.Ident)
			if !ok || list.Obj == nil {
				return true
			}
			declaration, ok := list.Obj.Decl.(*ast.ValueSpec)
			if !ok {
				return true
			}
			contains := false
			ast.Inspect(declaration, func(node ast.Node) bool {
				if literal, ok := node.(*ast.BasicLit); ok && literal.Kind == token.STRING && literal.Value == `"session_titles"` {
					contains = true
				}
				return true
			})
			if target, ok := assignment.Lhs[0].(*ast.Ident); ok && contains {
				lists[target.Obj] = true
			}
			return true
		})
		if len(lists) == 0 {
			return
		}
		ordinal := 0
		ast.Inspect(node, func(node ast.Node) bool {
			loop, ok := node.(*ast.RangeStmt)
			if !ok {
				return true
			}
			list, ok := loop.X.(*ast.Ident)
			if !ok || !lists[list.Obj] {
				return true
			}
			table, ok := loop.Value.(*ast.Ident)
			if !ok {
				return true
			}
			ast.Inspect(loop.Body, func(node ast.Node) bool {
				chain, ok := node.(*ast.BinaryExpr)
				if !ok || chain.Op != token.ADD {
					return true
				}
				left, ok := chain.X.(*ast.BasicLit)
				right, variable := chain.Y.(*ast.Ident)
				if ok && variable && left.Value == "`select count(*) from `" && right.Obj == table.Obj {
					ordinal++
					sites = append(sites, titleCensusSite{file: file, where: where, kind: "sql session_titles runtime count",
						ordinal: ordinal, line: source.Positions.Position(chain.Pos()).Line, server: server})
				}
				return true
			})
			return true
		})
	})
	return sites
}
