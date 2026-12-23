package textreaders

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"slices"
	"strconv"
	"strings"
)

// eachValue calls judge with each string value of file the rule reads, at the node that holds it,
// with the innermost statement or value declaration that holds the node, if one does: each
// constant string expression no larger one holds, but a named constant alone, which is judged where
// it is declared; and each call of fmt.Sprintf or fmt.Errorf whose format is constant, with each
// constant argument written into its verb (formatted), whose arguments its format does not write
// in, constant or not, are read on. info is the type checker's record of file, nil for a file the
// build leaves out.
func eachValue(info *types.Info, file *ast.File, judge func(node, statement ast.Node, value string, formatted bool)) {
	var visit func(node ast.Node, stack []ast.Node) bool
	visit = func(node ast.Node, stack []ast.Node) bool {
		if call, ok := node.(*ast.CallExpr); ok {
			if format, args, ok := formatCall(info, call); ok {
				if value, ok := constantString(info, format); ok {
					formatted, written := formatValue(info, value, args)
					judge(call, statementOf(stack), formatted, true)
					for index, arg := range args {
						if !written[index] {
							ast.PreorderStack(arg, append(stack, call), visit)
						}
					}
					return false
				}
			}
		}
		expression, ok := node.(ast.Expr)
		if !ok {
			return true
		}
		value, ok := constantString(info, expression)
		if !ok {
			return true
		}
		switch ast.Unparen(expression).(type) {
		case *ast.Ident, *ast.SelectorExpr:
		default:
			judge(expression, statementOf(stack), value, false)
		}
		return false
	}
	ast.PreorderStack(file, nil, visit)
}

// statementOf is the innermost statement, but a block, or value declaration of stack, a node's
// enclosing nodes, or nil.
func statementOf(stack []ast.Node) ast.Node {
	for _, node := range slices.Backward(stack) {
		switch node.(type) {
		case *ast.BlockStmt:
		case ast.Stmt, *ast.ValueSpec:
			return node
		}
	}
	return nil
}

// accessConstants are the extents of the string constants of statement that name the access
// line's message, outside the statements it holds (a block's, a function literal's).
func accessConstants(info *types.Info, statement ast.Node) [][2]token.Pos {
	var extents [][2]token.Pos
	ast.Inspect(statement, func(node ast.Node) bool {
		if _, ok := node.(ast.Stmt); ok && node != statement {
			return false
		}
		expression, ok := node.(ast.Expr)
		if !ok {
			return true
		}
		value, ok := constantString(info, expression)
		if !ok {
			return true
		}
		if strings.Contains(value, accessLine) {
			extents = append(extents, [2]token.Pos{expression.Pos(), expression.End()})
		}
		return false
	})
	return extents
}

// constantOf is expression's constant value, or nil: the type checker's where it records one, and
// otherwise (a file the build leaves out, an import path, a struct tag, or an expression the
// language does not fold) that of a literal, a + of constant strings, strconv.Quote of a constant
// string, which a read writes as the quoted text of a constant, or fmt.Sprintf of a constant format
// and constant arguments, which a read writes as what fmt makes of them.
func constantOf(info *types.Info, expression ast.Expr) constant.Value {
	if info != nil {
		if value := info.Types[expression].Value; value != nil {
			return value
		}
	}
	switch expression := expression.(type) {
	case *ast.BasicLit:
		if value := constant.MakeFromLiteral(expression.Value, expression.Kind, 0); value.Kind() != constant.Unknown {
			return value
		}
	case *ast.ParenExpr:
		return constantOf(info, expression.X)
	case *ast.BinaryExpr:
		if expression.Op != token.ADD {
			return nil
		}
		x, y := constantOf(info, expression.X), constantOf(info, expression.Y)
		if x != nil && y != nil && x.Kind() == constant.String && y.Kind() == constant.String {
			return constant.BinaryOp(x, token.ADD, y)
		}
	case *ast.CallExpr:
		if len(expression.Args) == 1 && calls(info, expression, "strconv", "Quote") {
			if text, ok := constantString(info, expression.Args[0]); ok {
				return constant.MakeString(strconv.Quote(text))
			}
		}
		if len(expression.Args) > 0 && calls(info, expression, "fmt", "Sprintf") {
			if format, ok := constantString(info, expression.Args[0]); ok {
				if values, ok := goValues(info, expression.Args[1:]); ok {
					return constant.MakeString(fmt.Sprintf(format, values...))
				}
			}
		}
	}
	return nil
}

// constantString is expression's value where it is a constant string.
func constantString(info *types.Info, expression ast.Expr) (string, bool) {
	value := constantOf(info, expression)
	if value == nil || value.Kind() != constant.String {
		return "", false
	}
	return constant.StringVal(value), true
}

// calls reports whether call is of the function name of the package at path: by the type checker's
// record, or, where info is nil, by the package's name.
func calls(info *types.Info, call *ast.CallExpr, path, name string) bool {
	selector, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok || selector.Sel.Name != name {
		return false
	}
	if info != nil {
		function, ok := info.Uses[selector.Sel].(*types.Func)
		return ok && function.Pkg() != nil && function.Pkg().Path() == path
	}
	pkg, ok := selector.X.(*ast.Ident)
	return ok && pkg.Name == path
}

// formatCall is call's format and the arguments after it where call is of fmt.Sprintf or
// fmt.Errorf.
func formatCall(info *types.Info, call *ast.CallExpr) (format ast.Expr, args []ast.Expr, ok bool) {
	if len(call.Args) == 0 || !calls(info, call, "fmt", "Sprintf") && !calls(info, call, "fmt", "Errorf") {
		return nil, nil, false
	}
	return call.Args[0], call.Args[1:], true
}

// formatValue is format as fmt writes it with args where each is a constant. Otherwise it is format
// with each verb whose argument is a constant written as fmt writes that argument, %% as %, and
// each other verb as it stands. A verb's explicit argument index ([n], just before the verb's
// letter) chooses its argument and the next verb's, as fmt's does. A * width or precision, or an
// index anywhere else, leaves it and the rest of format as they stand, since what each verb takes
// is then no longer read from the verb alone. written holds, for each of args, whether value holds
// it.
func formatValue(info *types.Info, format string, args []ast.Expr) (value string, written []bool) {
	written = make([]bool, len(args))
	if values, ok := goValues(info, args); ok {
		for index := range written {
			written[index] = true
		}
		return fmt.Sprintf(format, values...), written
	}
	var builder strings.Builder
	next := 0
	for at := 0; at < len(format); at++ {
		if format[at] != '%' {
			builder.WriteByte(format[at])
			continue
		}
		end := at + 1
		for end < len(format) && strings.IndexByte("+-# 0123456789.", format[end]) >= 0 {
			end++
		}
		spec, argument := format[at:end], next
		if end < len(format) && format[end] == '[' {
			closing := strings.IndexByte(format[end:], ']')
			index := 0
			if closing > 0 {
				index, _ = strconv.Atoi(format[end+1 : end+closing])
			}
			if index < 1 || end+closing+1 == len(format) {
				builder.WriteString(format[at:])
				break
			}
			argument, end = index-1, end+closing+1
		}
		if end == len(format) || strings.IndexByte("[*+-# 0123456789.", format[end]) >= 0 {
			builder.WriteString(format[at:])
			break
		}
		verb := format[at : end+1]
		at = end
		if format[end] == '%' {
			builder.WriteByte('%')
			continue
		}
		next = argument + 1
		var filled any
		if argument < len(args) {
			filled = goValue(constantOf(info, args[argument]))
		}
		if filled == nil {
			builder.WriteString(verb)
		} else {
			fmt.Fprintf(&builder, spec+format[end:end+1], filled)
			written[argument] = true
		}
	}
	return builder.String(), written
}

// goValues are args as the Go values fmt formats, where each is a constant goValue takes.
func goValues(info *types.Info, args []ast.Expr) ([]any, bool) {
	values := make([]any, len(args))
	for index, arg := range args {
		if values[index] = goValue(constantOf(info, arg)); values[index] == nil {
			return nil, false
		}
	}
	return values, true
}

// goValue is value as the Go value fmt formats, or nil for no constant.
func goValue(value constant.Value) any {
	if value == nil {
		return nil
	}
	switch value.Kind() {
	case constant.String:
		return constant.StringVal(value)
	case constant.Bool:
		return constant.BoolVal(value)
	case constant.Int:
		if exact, ok := constant.Int64Val(value); ok {
			return exact
		}
	case constant.Float:
		float, _ := constant.Float64Val(value)
		return float
	}
	return nil
}
