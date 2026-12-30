package main

import (
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/build/constraint"
	"go/types"
	"os"
	"path"
	"path/filepath"
	"strings"
)

const refusalForwardsPath = "github.com/sjawhar/envoy/internal/dispatch/apirefusal"

func (p *pkg) isRefusalForwardList(d *decl) bool {
	return p.refusalForwardCall(d) != nil
}

func (p *pkg) refusalForwardCall(d *decl) *ast.CallExpr {
	if p.sourceLabel() != "core" || d.kind != "init" {
		return nil
	}
	body := d.node.(*ast.FuncDecl).Body
	if body == nil || len(body.List) != 1 {
		return nil
	}
	stmt, ok := body.List[0].(*ast.ExprStmt)
	if !ok {
		return nil
	}
	call, ok := ast.Unparen(stmt.X).(*ast.CallExpr)
	if !ok {
		return nil
	}
	var id *ast.Ident
	switch fun := ast.Unparen(call.Fun).(type) {
	case *ast.Ident:
		id = fun
	case *ast.SelectorExpr:
		id = fun.Sel
	}
	if id != nil && isRefusalForwardsFunc(p.info.Uses[id]) {
		return call
	}
	return nil
}

func isRefusalForwardsFunc(obj types.Object) bool {
	fn, ok := obj.(*types.Func)
	return ok && fn.Pkg() != nil && fn.Pkg().Path() == refusalForwardsPath &&
		fn.Pkg().Scope().Lookup("Forwards") == fn
}

func (rw *rewriter) addRefusalForwards(root string, out fileChanges) error {
	if rw.p.sourceLabel() != "core" {
		return nil
	}
	groups := map[string][]string{}
	for _, d := range rw.p.decls {
		call := rw.p.refusalForwardCall(d)
		if call == nil {
			for node := range ast.Preorder(d.node) {
				if id, ok := node.(*ast.Ident); ok && isRefusalForwardsFunc(rw.p.info.Uses[id]) {
					return fmt.Errorf("%s: call apirefusal.Forwards directly as the only statement in an init", rw.fset.Position(id.Pos()))
				}
			}
			continue
		}
		if call.Ellipsis.IsValid() || len(call.Args) == 0 {
			return fmt.Errorf("%s: apirefusal.Forwards needs explicit function arguments without variadic expansion", rw.fset.Position(call.Pos()))
		}
		if err := rw.checkRefusalForwardFile(root, out, d.file); err != nil {
			return fmt.Errorf("%s: %w", rw.fset.Position(call.Pos()), err)
		}
		for i, arg := range call.Args {
			target, text, err := rw.refusalForwardArgument(arg)
			if err != nil {
				return fmt.Errorf("%s: apirefusal.Forwards argument %d: %w", rw.fset.Position(arg.Pos()), i+1, err)
			}
			dest := rw.dest[target]
			if dest == "" {
				return fmt.Errorf("%s: no destination for apirefusal.Forwards argument %s", rw.fset.Position(arg.Pos()), target.name())
			}
			groups[dest] = append(groups[dest], text)
		}
	}
	for _, dest := range sorted(groups) {
		if err := rw.stageRefusalForwards(root, out, dest, groups[dest]); err != nil {
			return err
		}
	}
	return nil
}

func (rw *rewriter) checkRefusalForwardFile(root string, out fileChanges, f *file) error {
	for _, group := range f.ast.Comments {
		if group.Pos() >= f.ast.Package {
			break
		}
		for _, c := range group.List {
			if constraint.IsGoBuild(c.Text) || constraint.IsPlusBuild(c.Text) {
				return errors.New("move apirefusal.Forwards registrations from build-constrained files by hand")
			}
		}
	}
	name := strings.TrimSuffix(f.name, ".go")
	if underscore := strings.LastIndexByte(name, '_'); underscore >= 0 {
		suffix := name[underscore+1:]
		ctx := rw.ctx
		if suffix == ctx.GOOS || suffix == ctx.GOARCH ||
			suffix == "linux" && ctx.GOOS == "android" ||
			suffix == "solaris" && ctx.GOOS == "illumos" ||
			suffix == "darwin" && ctx.GOOS == "ios" {
			return errors.New("move apirefusal.Forwards registrations from platform-specific files by hand")
		}
	}
	if content, staged := out[filepath.Join(root, f.name)]; staged && content == nil {
		for _, spec := range f.ast.Imports {
			if spec.Name != nil && spec.Name.Name == "_" {
				return fmt.Errorf("keep the side-effect import %s in the source package before splitting apirefusal.Forwards", spec.Path.Value)
			}
		}
	}
	return nil
}

func (rw *rewriter) refusalForwardArgument(arg ast.Expr) (*decl, string, error) {
	var fn *types.Func
	var pointer bool
	switch expr := ast.Unparen(arg).(type) {
	case *ast.Ident:
		fn, _ = rw.p.info.Uses[expr].(*types.Func)
	case *ast.SelectorExpr:
		sel := rw.p.info.Selections[expr]
		if sel == nil || sel.Kind() != types.MethodExpr || len(sel.Index()) != 1 {
			return nil, "", errors.New("expected a direct method expression on a source type")
		}
		fn, _ = sel.Obj().(*types.Func)
		recv := types.Unalias(sel.Recv())
		if ptr, ok := recv.(*types.Pointer); ok {
			pointer = true
			recv = types.Unalias(ptr.Elem())
		}
		if named, ok := recv.(*types.Named); !ok || named.TypeArgs().Len() != 0 {
			return nil, "", errors.New("expected a method expression on a non-generic named receiver")
		}
	}
	if fn == nil {
		return nil, "", errors.New("expected a source function name or a direct method expression")
	}
	d := rw.p.declOf(fn)
	if d == nil || d.kind != "func" && d.kind != "method" {
		return nil, "", fmt.Errorf("%s is not a function or method declared in the source package", fn.FullName())
	}
	name := rw.renamed(fn)
	if d.kind == "method" {
		recv := rw.newReceiver(d)
		if pointer {
			recv = "(*" + recv + ")"
		}
		name = recv + "." + name
	}
	return d, name, nil
}

func (rw *rewriter) stageRefusalForwards(root string, out fileChanges, dest string, args []string) error {
	dir := rw.packageDir(root, dest)
	pkg := path.Base(rw.packagePath(dest))
	used, err := externalPackageNames(dir, pkg, out)
	if errors.Is(err, os.ErrNotExist) {
		used = map[string]bool{}
		for _, d := range rw.p.decls {
			if d.recv == "" && rw.dest[d] == dest {
				for _, name := range d.names {
					used[rw.renameDecl(d, name)] = true
				}
			}
		}
	} else if err != nil {
		return err
	}
	alias := "apirefusal"
	for used[alias] {
		alias += "_"
	}
	var content bytes.Buffer
	fmt.Fprintf(&content, "// Code generated by apimove. DO NOT EDIT.\n\npackage %s\n\nimport ", pkg)
	if alias != "apirefusal" {
		fmt.Fprintf(&content, "%s ", alias)
	}
	fmt.Fprintf(&content, "%q\n\nfunc init() {\n\t%s.Forwards(\n", refusalForwardsPath, alias)
	for _, arg := range args {
		fmt.Fprintf(&content, "\t\t%s,\n", arg)
	}
	content.WriteString("\t)\n}\n")
	filename := filepath.Join(dir, "refusal_forwards.go")
	if prior, staged := out[filename]; staged && prior == nil {
		out[filename] = content.Bytes()
		return nil
	}
	return out.create(filename, content.Bytes())
}
