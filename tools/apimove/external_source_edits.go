package main

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

const runtimeEnvoyPath = "packages/envoy/"

type runtimeSourceEdit struct {
	path     ast.Expr
	old, new ast.Expr
	target   string
}

func (rw *rewriter) rewriteRuntimeSourceEdits(root, moduleDir string, out fileChanges) error {
	sources := map[string]*file{}
	for _, source := range rw.p.files {
		filename := filepath.Join(packageDir(root, rw.p.home()), source.name)
		if _, changed := out[filename]; changed {
			sources[runtimePath(moduleDir, filename)] = source
		}
	}
	if len(sources) == 0 {
		return nil
	}
	filename := filepath.Join(moduleDir, "cmd", "dispatchd", "merge_bot_runtime_test.go")
	src, err := externalSource(filename, out)
	if errors.Is(err, os.ErrNotExist) || err == nil && src == nil {
		return nil
	}
	if err != nil {
		return err
	}
	fset := token.NewFileSet()
	parsed, err := parser.ParseFile(fset, filename, src, 0)
	if err != nil {
		return err
	}
	pos := fset.File(parsed.Package)
	var edits []textEdit
	replace := func(expr ast.Expr, text string) {
		edits = append(edits, textEdit{pos.Offset(expr.Pos()), pos.Offset(expr.End()), quoteRuntimeSourceEdit(expr, text)})
	}
	constPaths := map[*ast.Object][]runtimeSourceEdit{}
	constUses := map[*ast.Object]int{}
	for node := range ast.Preorder(parsed) {
		if id, ok := node.(*ast.Ident); ok && runtimePathConst(id) != nil && id.Pos() != id.Obj.Pos() {
			constUses[id.Obj]++
		}
		list, ok := node.(*ast.CompositeLit)
		if !ok {
			continue
		}
		array, ok := list.Type.(*ast.ArrayType)
		if !ok {
			continue
		}
		name, ok := array.Elt.(*ast.Ident)
		if !ok || name.Name != "runtimeMutation" {
			continue
		}
		for _, entry := range list.Elts {
			mutation, ok := entry.(*ast.CompositeLit)
			if !ok || len(mutation.Elts) != 3 {
				return fmt.Errorf("%s: expected runtimeMutation with file, old text and new text", fset.Position(entry.Pos()))
			}
			path, err := runtimeSourcePath(mutation.Elts[0], true)
			if err != nil {
				file := mutation.Elts[0]
				return fmt.Errorf("%s: resolve runtime mutation source path %q: %w", fset.Position(file.Pos()), src[pos.Offset(file.Pos()):pos.Offset(file.End())], err)
			}
			source := sources[path]
			if source == nil {
				continue
			}
			edit := runtimeSourceEdit{path: mutation.Elts[0], old: mutation.Elts[1], new: mutation.Elts[2]}
			edit.target, err = rw.relocateRuntimeSourceEdit(root, moduleDir, out, path, source, edit, replace)
			if err != nil {
				return fmt.Errorf("%s: %w", fset.Position(entry.Pos()), err)
			}
			if edit.target == path {
				continue
			}
			if id, ok := edit.path.(*ast.Ident); ok && runtimePathConst(id) != nil {
				constPaths[id.Obj] = append(constPaths[id.Obj], edit)
			} else {
				replace(edit.path, edit.target)
			}
		}
	}
	for obj, changes := range constPaths {
		first := changes[0]
		if len(changes) == constUses[obj] && !slices.ContainsFunc(changes, func(edit runtimeSourceEdit) bool {
			return edit.target != first.target
		}) {
			replace(runtimePathConst(first.path.(*ast.Ident)), first.target)
			continue
		}
		for _, edit := range changes {
			replace(edit.path, edit.target)
		}
	}
	if len(edits) != 0 {
		updated, err := applyRuntimeSourceEdits(string(src), edits)
		if err != nil {
			return fmt.Errorf("%s: %w", filename, err)
		}
		out[filename] = []byte(updated)
	}
	return nil
}

func runtimePathConst(id *ast.Ident) ast.Expr {
	if id.Obj == nil || id.Obj.Kind != ast.Con {
		return nil
	}
	spec, ok := id.Obj.Decl.(*ast.ValueSpec)
	if !ok || len(spec.Names) != len(spec.Values) {
		return nil
	}
	for i, name := range spec.Names {
		if name.Obj == id.Obj {
			return spec.Values[i]
		}
	}
	return nil
}

func runtimeSourcePath(expr ast.Expr, allowConst bool) (string, error) {
	switch x := ast.Unparen(expr).(type) {
	case *ast.BasicLit:
		if x.Kind == token.STRING {
			return strconv.Unquote(x.Value)
		}
	case *ast.Ident:
		if value := runtimePathConst(x); allowConst && value != nil {
			return runtimeSourcePath(value, false)
		}
	case *ast.BinaryExpr:
		if x.Op == token.ADD {
			left, err := runtimeSourcePath(x.X, allowConst)
			if err != nil {
				return "", err
			}
			right, err := runtimeSourcePath(x.Y, allowConst)
			return left + right, err
		}
	}
	return "", fmt.Errorf("expected a string literal or path constant, got %T", expr)
}

// runtimePath is how the runtime tests name a file of the module.
func runtimePath(moduleDir, filename string) string {
	return runtimeEnvoyPath + filepath.ToSlash(strings.TrimPrefix(filename, moduleDir+string(filepath.Separator)))
}

func (rw *rewriter) relocateRuntimeSourceEdit(root, moduleDir string, out fileChanges, path string, source *file, edit runtimeSourceEdit, replace func(ast.Expr, string)) (string, error) {
	targetPath := func(filename string) string { return runtimePath(moduleDir, filename) }
	files := map[string][]byte{}
	for _, d := range rw.p.decls {
		if d.file != source {
			continue
		}
		filename := filepath.Join(packageDir(root, rw.dest[d]), source.name)
		files[targetPath(filename)] = out[filename]
	}
	targets := sorted(files)
	fail := func(format string, args ...any) (string, error) {
		return "", fmt.Errorf("runtime source edit %s -> %v: %s", path, targets, fmt.Sprintf(format, args...))
	}
	old, err := runtimeSourcePath(edit.old, false)
	if err != nil || old == "" {
		return fail("expected nonempty old text as a string literal")
	}
	if count := bytes.Count(source.src, []byte(old)); count != 1 {
		return fail("anchor %q occurs %d times in the original source", old, count)
	}
	start := bytes.Index(source.src, []byte(old))
	end := start + len(old)
	positions := rw.fset.File(source.ast.Package)
	owner := rw.p.at(positions.Pos(start))
	if owner == nil || owner.file != source || owner.node.End() < positions.Pos(end) {
		for _, spec := range source.ast.Imports {
			if positions.Offset(spec.Path.Pos()) == start && positions.Offset(spec.Path.End()) == end {
				var matches []string
				for _, target := range targets {
					switch n := bytes.Count(files[target], []byte(old)); {
					case n > 1:
						return fail("import anchor %q occurs %d times in %s", old, n, target)
					case n == 1:
						matches = append(matches, target)
					}
				}
				if len(matches) != 1 {
					return fail("import anchor %q matches %v", old, matches)
				}
				return matches[0], nil
			}
		}
		return fail("anchor %q is outside a single declaration or import path", old)
	}
	filename := filepath.Join(packageDir(root, rw.dest[owner]), source.name)
	target := targetPath(filename)
	targets = []string{target}
	part, err := rw.fragment(owner, rw.dest[owner])
	if err != nil {
		return fail("render anchor %q: %v", old, err)
	}
	var oldEdits []textEdit
	for _, change := range part.edits {
		if change.start >= end || change.end < start || change.end == start && change.start < start {
			continue
		}
		if change.start < start || change.end > end {
			return fail("anchor %q crosses a rewritten source span", old)
		}
		oldEdits = append(oldEdits, textEdit{change.start - start, change.end - start, change.text})
	}
	newOld, err := applyRuntimeSourceEdits(old, oldEdits)
	if err != nil {
		return fail("render anchor %q: %v", old, err)
	}
	if count := bytes.Count(files[target], []byte(newOld)); newOld == "" || count != 1 {
		return fail("rewritten anchor %q occurs %d times in the target", newOld, count)
	}
	if target != path || newOld != old {
		if err := rw.rewriteRuntimeReplacement(owner, start, end, files[target], edit.new, replace); err != nil {
			return fail("rewrite replacement for %q: %v", old, err)
		}
	}
	if newOld != old {
		replace(edit.old, newOld)
	}
	return target, nil
}

type runtimeTextLiteral struct {
	expr  *ast.BasicLit
	start int
	text  string
}

func runtimeReplacementText(expr ast.Expr, text *strings.Builder, literals *[]runtimeTextLiteral) error {
	switch x := ast.Unparen(expr).(type) {
	case *ast.BasicLit:
		value, err := runtimeSourcePath(x, false)
		if err != nil {
			return err
		}
		*literals = append(*literals, runtimeTextLiteral{x, text.Len(), value})
		text.WriteString(value)
		return nil
	case *ast.Ident:
		text.WriteString("apimoveRuntimeString")
		return nil
	case *ast.BinaryExpr:
		if x.Op == token.ADD {
			if err := runtimeReplacementText(x.X, text, literals); err != nil {
				return err
			}
			return runtimeReplacementText(x.Y, text, literals)
		}
	}
	return fmt.Errorf("expected replacement made of string literals and concatenation, got %T", expr)
}

// rewriteRuntimeReplacement gives the names in a replacement the form that they have in moved, the
// file that holds the owner after the move.
func (rw *rewriter) rewriteRuntimeReplacement(owner *decl, start, end int, moved []byte, expr ast.Expr, replace func(ast.Expr, string)) error {
	var text strings.Builder
	var literals []runtimeTextLiteral
	if err := runtimeReplacementText(expr, &text, &literals); err != nil {
		return err
	}
	if len(literals) == 0 {
		return fmt.Errorf("replacement has no string literal")
	}
	original := owner.file.src
	overlay := string(original[:start]) + text.String() + string(original[end:])
	fset := token.NewFileSet()
	parsed, err := parser.ParseFile(fset, owner.file.name, overlay, 0)
	if err != nil {
		return fmt.Errorf("parse original source with the replacement applied: %w", err)
	}
	pos := fset.File(parsed.Package)
	from, to := pos.Pos(start), pos.Pos(start+text.Len())
	var receiver types.Object
	originalFunc, _ := owner.node.(*ast.FuncDecl)
	if originalFunc != nil && originalFunc.Recv != nil && len(originalFunc.Recv.List[0].Names) == 1 {
		receiver = rw.p.info.Defs[originalFunc.Recv.List[0].Names[0]]
	}
	var edits []textEdit
	var unresolved error
	rewrite := func(id *ast.Ident, obj types.Object, selected bool) {
		d := rw.p.declOf(obj)
		if id.Pos() < from || id.End() > to || d == nil {
			return
		}
		name := rw.renamed(obj)
		// Each Server embeds the one of core, so a selection finds a method of core with no package.
		if !isField(obj) && rw.dest[d] != rw.dest[owner] && !(selected && rw.dest[d] == "core") {
			pkg := ""
			if !selected {
				pkg = importedAs(moved, rw.packagePath(rw.dest[d]))
			}
			if pkg == "" {
				unresolved = fmt.Errorf("%s goes to %s, which the file of the replacement in %s does not name", id.Name, rw.dest[d], rw.dest[owner])
				return
			}
			name = qualified(pkg, name)
		}
		if name != id.Name {
			edits = append(edits, textEdit{pos.Offset(id.Pos()) - start, pos.Offset(id.End()) - start, name})
		}
	}
	ast.PreorderStack(parsed, nil, func(node ast.Node, stack []ast.Node) bool {
		if unresolved != nil || node.End() <= from || node.Pos() >= to {
			return false
		}
		switch n := node.(type) {
		case *ast.SelectorExpr:
			if id, ok := ast.Unparen(n.X).(*ast.Ident); ok && receiver != nil && id.Obj != nil &&
				pos.Offset(id.Obj.Pos()) == rw.fset.PositionFor(receiver.Pos(), false).Offset {
				obj, _, _ := types.LookupFieldOrMethod(receiver.Type(), true, rw.p.types, n.Sel.Name)
				rewrite(n.Sel, obj, true)
			}
		case *ast.Ident:
			switch parent := stack[len(stack)-1].(type) {
			case *ast.SelectorExpr:
				if parent.Sel == n {
					return true
				}
			case *ast.KeyValueExpr:
				if parent.Key == n {
					return true
				}
			case *ast.StarExpr:
				if isReceiver(stack) && n.Name == rw.p.serverName() {
					if from <= n.Pos() && n.Name != "Server" && rw.dest[owner] != rw.p.home() {
						edits = append(edits, textEdit{pos.Offset(n.Pos()) - start, pos.Offset(n.End()) - start, "Server"})
					}
					return true // the package that takes the method declares its own Server
				}
			case *ast.FuncDecl:
				if parent.Name == n && originalFunc != nil && pos.Offset(parent.Pos()) == rw.fset.PositionFor(originalFunc.Pos(), false).Offset {
					rewrite(n, rw.p.info.Defs[originalFunc.Name], true)
					return true
				}
			}
			if n.Obj == nil || n.Obj == parsed.Scope.Lookup(n.Name) {
				rewrite(n, rw.p.types.Scope().Lookup(n.Name), false)
			}
		}
		return true
	})
	if unresolved != nil {
		return unresolved
	}
	remaining := len(edits)
	for _, literal := range literals {
		var changes []textEdit
		for _, edit := range edits {
			if edit.start >= literal.start && edit.end <= literal.start+len(literal.text) {
				changes = append(changes, textEdit{edit.start - literal.start, edit.end - literal.start, edit.text})
			}
		}
		if len(changes) == 0 {
			continue
		}
		remaining -= len(changes)
		value, err := applyRuntimeSourceEdits(literal.text, changes)
		if err != nil {
			return err
		}
		replace(literal.expr, value)
	}
	if remaining != 0 {
		return fmt.Errorf("a rewritten name crosses a replacement string boundary")
	}
	return nil
}

// isReceiver says whether the innermost field on the stack is the receiver of a method.
func isReceiver(stack []ast.Node) bool {
	i := slices.IndexFunc(stack, func(node ast.Node) bool { _, ok := node.(*ast.FuncDecl); return ok })
	if i < 0 || i+1 >= len(stack) {
		return false
	}
	return stack[i+1] == ast.Node(stack[i].(*ast.FuncDecl).Recv)
}

// importedAs is the name by which a file imports a package, or "" where it does not import it.
func importedAs(src []byte, path string) string {
	parsed, err := parser.ParseFile(token.NewFileSet(), "", src, parser.ImportsOnly)
	if err != nil {
		return ""
	}
	for _, spec := range parsed.Imports {
		if imported, err := strconv.Unquote(spec.Path.Value); err == nil && imported == path {
			if spec.Name != nil {
				return spec.Name.Name
			}
			return path[strings.LastIndexByte(path, '/')+1:]
		}
	}
	return ""
}

func quoteRuntimeSourceEdit(expr ast.Expr, value string) string {
	if literal, ok := expr.(*ast.BasicLit); ok && strings.HasPrefix(literal.Value, "`") && !strings.ContainsAny(value, "`\r") {
		return "`" + value + "`"
	}
	return strconv.Quote(value)
}

func applyRuntimeSourceEdits(text string, edits []textEdit) (string, error) {
	slices.SortFunc(edits, func(a, b textEdit) int {
		return cmp.Or(cmp.Compare(a.start, b.start), cmp.Compare(a.end, b.end))
	})
	var updated strings.Builder
	previous := 0
	for _, edit := range edits {
		if edit.start < previous || edit.end < edit.start || edit.end > len(text) {
			return "", fmt.Errorf("overlapping or out-of-range source edit [%d,%d)", edit.start, edit.end)
		}
		updated.WriteString(text[previous:edit.start])
		updated.WriteString(edit.text)
		previous = edit.end
	}
	updated.WriteString(text[previous:])
	return updated.String(), nil
}
