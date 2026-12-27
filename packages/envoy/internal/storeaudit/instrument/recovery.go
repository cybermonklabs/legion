package instrument

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/types"
	"os"
)

const (
	reasonInterface = "an interface method has no closed set of original targets"
	reasonBodyless  = "the original target has no Go body to read"
	reasonRecovers  = "the original target's own body calls recover"
	reasonForwards  = "the original target's own body calls no recover"
	reasonDeferred  = "the original callable stays directly deferred"
	reasonLaunched  = "a launched call is never directly deferred"
	reasonLiteral   = "the original literal body stays the called function"
)

// relay says whether a wrapper of fn must relay a panic to it. Only the exact original body proves
// that fn cannot call recover itself, so an interface method always gets one.
func (c *census) relay(fn *types.Func) (bool, string, error) {
	fn = fn.Origin()
	if abstract(fn) {
		return true, reasonInterface, nil
	}
	if own := c.byFunc[fn]; own != nil {
		predeclared := func(name *ast.Ident) bool {
			return own.pkg.info.Uses[name] == types.Universe.Lookup("recover")
		}
		if recovers(own.body, predeclared) {
			return true, reasonRecovers, nil
		}
		return false, reasonForwards, nil
	}
	body, err := c.program.body(fn)
	switch {
	case err != nil:
		return false, "", err
	case body == nil:
		return true, reasonBodyless, nil
	case recovers(body, func(name *ast.Ident) bool {
		return name.Obj == nil && fn.Pkg().Scope().Lookup("recover") == nil
	}):
		return true, reasonRecovers, nil
	}
	return false, reasonForwards, nil
}

func recovers(body *ast.BlockStmt, predeclared func(*ast.Ident) bool) bool {
	found := false
	ast.Inspect(body, func(node ast.Node) bool {
		if _, literal := node.(*ast.FuncLit); literal {
			return false
		}
		if call, ok := node.(*ast.CallExpr); ok {
			if name, ok := ast.Unparen(call.Fun).(*ast.Ident); ok && name.Name == "recover" && predeclared(name) {
				found = true
			}
		}
		return !found
	})
	return found
}

// body reads the pinned original source of a dependency's function, whose body the typecheck left
// out.
func (p *program) body(fn *types.Func) (*ast.BlockStmt, error) {
	at := p.position(fn.Pos())
	if at.Filename == "" {
		return nil, nil
	}
	file := p.bodies[at.Filename]
	if file == nil {
		data, err := os.ReadFile(at.Filename)
		if err != nil {
			return nil, fmt.Errorf("instrument: read the body of %s: %w", fn.FullName(), err)
		}
		if file, err = parser.ParseFile(p.fset, at.Filename, data, 0); err != nil {
			return nil, fmt.Errorf("instrument: read the body of %s: %w", fn.FullName(), err)
		}
		p.bodies[at.Filename] = file
	}
	for _, decl := range file.Decls {
		declared, ok := decl.(*ast.FuncDecl)
		if !ok {
			continue
		}
		if own := p.position(declared.Name.Pos()); own.Line == at.Line && own.Column == at.Column {
			return declared.Body, nil
		}
	}
	return nil, fmt.Errorf("instrument: %s has no declaration at %s", fn.FullName(), at)
}
