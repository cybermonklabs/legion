package capabilitycensus

import (
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

const (
	dispatchPrefix   = report.ModulePath + "/internal/dispatch/"
	singleflightPath = "golang.org/x/sync/singleflight"
)

var onceWrappers = []string{"OnceFunc", "OnceValue", "OnceValues"}

type sharedWork struct {
	pass   *analysis.Pass
	table  Census
	strips map[string][]string
}

func sharedWorkFaults(pass *analysis.Pass, table Census) {
	path := pass.Pkg.Path()
	if len(table.RequestStrips) == 0 || !strings.HasPrefix(path, dispatchPrefix) && path != serverPath || strings.HasSuffix(pass.Pkg.Name(), "test") {
		return
	}
	w := &sharedWork{pass: pass, table: table, strips: map[string][]string{}}
	for _, strip := range slices.Sorted(maps.Keys(table.RequestStrips)) {
		key := table.RequestStrips[strip]
		w.strips[key] = append(w.strips[key], strip)
	}
	var files []*ast.File
	for _, file := range pass.Files {
		if !isTestFile(pass, file) {
			files = append(files, file)
		}
	}
	w.stripFaults(files)
	for _, file := range files {
		for _, declared := range file.Decls {
			fn, ok := declared.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(visited ast.Node) bool {
				switch x := visited.(type) {
				case *ast.CallExpr:
					w.call(fn.Body, x)
				case *ast.SendStmt:
					w.hand(fn.Body, x.Value, "sent on "+types.ExprString(x.Chan))
				case *ast.AssignStmt:
					if x.Tok != token.ASSIGN || len(x.Lhs) != len(x.Rhs) {
						break
					}
					for index, target := range x.Lhs {
						if !w.own(target) {
							w.hand(fn.Body, x.Rhs[index], "stored in "+types.ExprString(target))
						}
					}
				}
				return true
			})
		}
	}
}

func (w *sharedWork) call(body *ast.BlockStmt, c *ast.CallExpr) {
	fn := calledIn(w.pass.TypesInfo, c)
	if fn == nil || fn.Signature().Recv() == nil {
		return
	}
	switch {
	case fn.Pkg().Path() == singleflightPath && (fn.Name() == "Do" || fn.Name() == "DoChan"):
		for _, argument := range c.Args {
			if t := w.pass.TypesInfo.TypeOf(argument); t != nil {
				if _, isFunc := t.Underlying().(*types.Signature); isFunc {
					w.hand(body, argument, "handed to singleflight.Group."+fn.Name()+", which runs it once for every caller that joins its key")
				}
			}
		}
	case fn.FullName() == "(*sync.Once).Do" && len(c.Args) == 1:
		if selector, ok := ast.Unparen(c.Fun).(*ast.SelectorExpr); ok && !w.own(selector.X) {
			w.hand(body, c.Args[0], "handed to sync.Once.Do on "+types.ExprString(selector.X)+", which is not the function's own")
		}
	}
}

func (w *sharedWork) own(target ast.Expr) bool {
	info := w.pass.TypesInfo
	switch x := ast.Unparen(target).(type) {
	case *ast.Ident:
		if x.Name == "_" {
			return true
		}
		variable, ok := info.ObjectOf(x).(*types.Var)
		if !ok || packageLevel(variable) || variable.IsField() {
			return false
		}
		_, pointer := variable.Type().Underlying().(*types.Pointer)
		return !pointer
	case *ast.SelectorExpr:
		selection, ok := info.Selections[x]
		if !ok || selection.Kind() != types.FieldVal {
			return false
		}
		if named := namedOf(info.TypeOf(x.X)); named != nil && named.Obj().Pkg() != nil {
			if _, scoped := w.table.RequestScoped[named.Obj().Pkg().Name()+"."+named.Obj().Name()]; scoped {
				return true
			}
		}
		return !selection.Indirect() && w.own(x.X)
	case *ast.IndexExpr:
		if t := info.TypeOf(x.X); t != nil {
			if _, array := t.Underlying().(*types.Array); array {
				return w.own(x.X)
			}
		}
	}
	return false
}

func (w *sharedWork) hand(body *ast.BlockStmt, value ast.Expr, how string) {
	for _, literal := range w.literals(body, value, map[*types.Var]bool{}) {
		for _, key := range slices.Sorted(maps.Keys(w.strips)) {
			variable, use := w.handedOn(literal, key)
			if use == nil {
				continue
			}
			site, _ := report.SiteOf(w.pass, use.Pos())
			report.Reportf(w.pass, value.Pos(), "%s: %s: a function value %s, captures %s and hands it on with the steps a context holds under that key, at %s:%d: "+
				"take them off with %s before any transaction it opens, or capture no context", checkStop, key, how, variable.Name(), site.Path, site.Line,
				strings.Join(w.strips[key], " or "))
		}
	}
}

func (w *sharedWork) literals(body *ast.BlockStmt, value ast.Expr, seen map[*types.Var]bool) []*ast.FuncLit {
	info := w.pass.TypesInfo
	var found []*ast.FuncLit
	switch x := ast.Unparen(value).(type) {
	case *ast.FuncLit:
		found = append(found, x)
	case *ast.UnaryExpr:
		found = w.literals(body, x.X, seen)
	case *ast.CompositeLit:
		for _, element := range x.Elts {
			if pair, ok := element.(*ast.KeyValueExpr); ok {
				element = pair.Value
			}
			found = append(found, w.literals(body, element, seen)...)
		}
	case *ast.CallExpr:
		var handed []ast.Expr
		fn := calledIn(info, x)
		switch {
		case info.Types[x.Fun].IsType(), fn != nil && fn.Pkg().Path() == "sync" && slices.Contains(onceWrappers, fn.Name()):
			handed = x.Args
		case appendCall(info, x) && !x.Ellipsis.IsValid():
			handed = x.Args[1:]
		}
		for _, argument := range handed {
			found = append(found, w.literals(body, argument, seen)...)
		}
	case *ast.Ident:
		variable, ok := info.Uses[x].(*types.Var)
		if !ok || packageLevel(variable) || variable.IsField() || seen[variable] {
			break
		}
		seen[variable] = true
		ast.Inspect(body, func(visited ast.Node) bool {
			switch y := visited.(type) {
			case *ast.AssignStmt:
				for index, target := range y.Lhs {
					if ident, ok := ast.Unparen(target).(*ast.Ident); ok && info.ObjectOf(ident) == variable && len(y.Lhs) == len(y.Rhs) {
						found = append(found, w.literals(body, y.Rhs[index], seen)...)
					}
				}
			case *ast.ValueSpec:
				for index, name := range y.Names {
					if info.Defs[name] == variable && index < len(y.Values) {
						found = append(found, w.literals(body, y.Values[index], seen)...)
					}
				}
			}
			return true
		})
	}
	return found
}

func appendCall(info *types.Info, c *ast.CallExpr) bool {
	ident, ok := ast.Unparen(c.Fun).(*ast.Ident)
	if !ok || ident.Name != "append" {
		return false
	}
	_, builtin := info.Uses[ident].(*types.Builtin)
	return builtin
}

func (w *sharedWork) handedOn(literal *ast.FuncLit, key string) (*types.Var, *ast.Ident) {
	info := w.pass.TypesInfo
	parents := program.ParentsIn(literal.Body)
	var uses []*ast.Ident
	ast.Inspect(literal.Body, func(visited ast.Node) bool {
		if ident, ok := visited.(*ast.Ident); ok {
			uses = append(uses, ident)
		}
		return true
	})
	for _, use := range uses {
		variable, ok := info.Uses[use].(*types.Var)
		if !ok || packageLevel(variable) || variable.IsField() || variable.Pos() >= literal.Pos() && variable.Pos() < literal.End() ||
			!carriesContext(variable.Type()) {
			continue
		}
		if w.handsOn(parents, use, key) {
			return variable, use
		}
	}
	return nil, nil
}

func (w *sharedWork) handsOn(parents map[ast.Node]ast.Node, use *ast.Ident, key string) bool {
	info := w.pass.TypesInfo
	var at ast.Expr = use
	for {
		parent := parents[at]
		for {
			paren, ok := parent.(*ast.ParenExpr)
			if !ok {
				break
			}
			at, parent = paren, parents[paren]
		}
		switch x := parent.(type) {
		case *ast.CallExpr:
			fn := calledIn(info, x)
			if fn == nil || len(x.Args) == 0 || x.Args[0] != at {
				return true
			}
			if w.table.RequestStrips[funcName(fn)] == key {
				return false
			}
			if fn.Pkg().Path() != "context" || !carriesContext(info.TypeOf(x)) {
				return true
			}
			at = x
		case *ast.SelectorExpr:
			selection, ok := info.Selections[x]
			switch {
			case !ok:
				return true
			case selection.Kind() == types.FieldVal:
				if !carriesContext(selection.Type()) {
					return false
				}
				at = x
			default:
				call, ok := parents[x].(*ast.CallExpr)
				if !ok || call.Fun != x {
					return true
				}
				if !carriesContext(info.TypeOf(call)) {
					return false
				}
				at = call
			}
		case *ast.BinaryExpr:
			return x.Op != token.EQL && x.Op != token.NEQ
		case *ast.AssignStmt:
			return !slices.Contains(x.Lhs, at)
		default:
			return true
		}
	}
}

func carriesContext(t types.Type) bool {
	if t == nil {
		return false
	}
	if named := namedOf(t); named != nil && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == "net/http" && named.Obj().Name() == "Request" {
		return true
	}
	if _, tuple := t.(*types.Tuple); tuple {
		return false
	}
	methods := types.NewMethodSet(t)
	for _, name := range []string{"Deadline", "Done", "Err", "Value"} {
		if methods.Lookup(nil, name) == nil {
			return false
		}
	}
	return true
}

func (w *sharedWork) stripFaults(files []*ast.File) {
	pass := w.pass
	name := pass.Pkg.Name()
	for _, strip := range slices.Sorted(maps.Keys(w.table.RequestStrips)) {
		key := w.table.RequestStrips[strip]
		stripPackage, stripFunc, _ := strings.Cut(strip, ".")
		keyPackage, keyType, _ := strings.Cut(key, ".")
		var fn *types.Func
		if stripPackage == name {
			fn, _ = pass.Pkg.Scope().Lookup(stripFunc).(*types.Func)
		}
		var declared *types.TypeName
		if keyPackage == name {
			declared, _ = pass.Pkg.Scope().Lookup(keyType).(*types.TypeName)
		}
		_, scoped := w.table.RequestScoped[key]
		switch {
		case fn == nil && declared == nil:
		case stripPackage != keyPackage:
			var named types.Object = declared
			if fn != nil {
				named = fn
			}
			report.Reportf(pass, named.Pos(), "%s: %s: Census.RequestStrips names it for %s, a key of another package, which only its own package stores under: "+
				"name a function of that package", checkStop, strip, key)
		case fn == nil:
			report.Reportf(pass, declared.Pos(), "%s: %s: Census.RequestStrips names it for this key, and package %s declares no function of that name: "+
				"take the entry off, or point it at the function", checkStop, strip, name)
		case declared == nil:
			report.Reportf(pass, fn.Pos(), "%s: %s: Census.RequestStrips names it for %s, and package %s declares no type of that name: point the entry at "+
				"the key its function clears", checkStop, strip, key, name)
		case !scoped:
			report.Reportf(pass, fn.Pos(), "%s: %s: Census.RequestStrips names it for %s, which Census.RequestScoped does not name: name the key there, "+
				"or take the entry off", checkStop, strip, key)
		case !w.clears(files, fn, key, map[string]bool{}):
			report.Reportf(pass, fn.Pos(), "%s: %s: Census.RequestStrips names it for %s, and a return of it answers no context that holds nil under "+
				"that key: return context.WithValue of the key and nil, or such a call of another key over another entry's call, or take the entry off",
				checkStop, strip, key)
		}
	}
}

func (w *sharedWork) clears(files []*ast.File, fn *types.Func, key string, seen map[string]bool) bool {
	name := funcName(fn)
	if seen[name] {
		return false
	}
	seen[name] = true
	var body *ast.BlockStmt
	for _, file := range files {
		for _, declared := range file.Decls {
			if decl, ok := declared.(*ast.FuncDecl); ok && w.pass.TypesInfo.Defs[decl.Name] == fn {
				body = decl.Body
			}
		}
	}
	if body == nil {
		return false
	}
	returns := 0
	clears := true
	ast.Inspect(body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			returns++
			clears = clears && len(x.Results) == 1 && w.clearsValue(files, x.Results[0], key, seen)
		}
		return true
	})
	return returns > 0 && clears
}

func (w *sharedWork) clearsValue(files []*ast.File, value ast.Expr, key string, seen map[string]bool) bool {
	info := w.pass.TypesInfo
	c, ok := ast.Unparen(value).(*ast.CallExpr)
	if !ok {
		return false
	}
	fn := calledIn(info, c)
	switch {
	case fn == nil:
		return false
	case fn.Pkg().Path() == "context" && fn.Name() == "WithValue" && len(c.Args) == 3:
		if keyName(info, c.Args[1]) == key {
			return nilValue(info, c.Args[2])
		}
		return w.clearsValue(files, c.Args[0], key, seen)
	case w.table.RequestStrips[funcName(fn)] == key && fn.Pkg() == w.pass.Pkg:
		return w.clears(files, fn, key, seen)
	}
	return false
}

func keyName(info *types.Info, key ast.Expr) string {
	literal, ok := ast.Unparen(key).(*ast.CompositeLit)
	if !ok || len(literal.Elts) > 0 {
		return ""
	}
	named := namedOf(info.TypeOf(literal))
	if named == nil || named.Obj().Pkg() == nil {
		return ""
	}
	return named.Obj().Pkg().Name() + "." + named.Obj().Name()
}

func nilValue(info *types.Info, value ast.Expr) bool {
	value = ast.Unparen(value)
	if info.Types[value].IsNil() {
		return true
	}
	c, ok := value.(*ast.CallExpr)
	return ok && len(c.Args) == 1 && info.Types[c.Fun].IsType() && nilValue(info, c.Args[0])
}
