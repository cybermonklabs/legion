package capabilitycensus

import (
	"go/ast"
	"go/token"
	"go/types"
	"iter"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// An origin that carries no error a writer maps makes no refusal at the call that hands it on
// (carriesNone). What that rests on is read once (readOutside), and its faults are found
// (sinkFaults): a function that changes what a form reads, and an error writer that maps an error
// by means the census does not read or answers a refusal to one it does not map.

// carriesNone reports whether an origin, by its kind, name and value (and its alternatives, of),
// makes no refusal at the call that hands it on: nil, a value a parameter brings (its caller's),
// the database's own error, a read of one row (whose not-found its own function makes where a
// writer maps pgx.ErrNoRows, readAnswered, and which is the database's own error where none
// does), a built error of a type a writer maps, of a module type that has no Unwrap, Is or As
// method (an error no mapping matches, which the writer answers 500), or of one whose Unwrap and
// Is the summary read into what it carries (program's Value 1, followed in follow), a sentinel a
// writer maps or that makes a refusal, or one no writer maps whose declared value carries none,
// while no function assigns it, and an error of a call outside the module of a form that carries
// no mapped error (outsideForm).
func (r *reader) carriesNone(kind program.ReadKind, name string, number int, seen map[string]bool) bool {
	switch kind {
	case program.ReadNil, program.ReadParam, program.ReadParamCall, program.ReadVariadic, program.ReadDatabase, program.ReadNotFound:
		return true
	case program.ReadBuilt:
		if _, mapped := r.mappedTypes[name]; mapped || name == apiErrorName || number == 1 {
			return true
		}
		named := r.moduleTypes[name]
		return named != nil && !r.decidesMatch(named)
	case program.ReadVar:
		if len(r.assigners[name]) > 0 {
			return false
		}
		_, mapped := r.mappedVars[name]
		_, refusal := r.refusalVars[name]
		if mapped || refusal || r.noRows[name] {
			return true
		}
		held, ok := r.sentinels[name]
		if !ok || seen[name] || len(held.from) == 0 {
			return false
		}
		seen[name] = true
		for _, read := range held.from {
			if !r.declaredCarriesNone(held.pkg, read, seen) {
				return false
			}
		}
		return true
	case program.ReadOutside:
		return number == 1 && r.outsideForm(name)
	}
	return false
}

// declaredCarriesNone is carriesNone for a read of a sentinel's declared value, and of what a
// built error of it carries where the summary read its type's Unwrap and Is (program's Value 1).
func (r *reader) declaredCarriesNone(pkg *program.Package, read program.Read, seen map[string]bool) bool {
	if read.Kind == program.ReadEither || read.Kind == program.ReadBuilt && read.Value == 1 {
		for _, each := range read.Of {
			if !r.declaredCarriesNone(pkg, each, seen) {
				return false
			}
		}
		if read.Kind == program.ReadEither {
			return true
		}
	}
	return r.carriesNone(read.Kind, pkg.Strings[read.Name], read.Value, seen)
}

// decidesMatch reports whether named or its pointer has an Unwrap, Is or As method, which can make
// errors.Is or errors.As match an error the writer maps.
func (r *reader) decidesMatch(named *types.Named) bool {
	if matches, read := r.matches[named]; read {
		return matches
	}
	matches := false
	for _, each := range []types.Type{named, types.NewPointer(named)} {
		set := types.NewMethodSet(each)
		for _, method := range []string{"Unwrap", "Is", "As"} {
			if set.Lookup(named.Obj().Pkg(), method) != nil {
				matches = true
			}
		}
	}
	r.matches[named] = matches
	return matches
}

// outsideForm reports whether name, a function outside the module (program.ReadOutside), is a
// form whose error carries no error a writer maps where the call meets its condition: fmt.Errorf
// and errors.New, context.Context's Err while no module type declares an Err of its own, and the
// functions of argumentErrors; none of a package a writer maps an error of, or whose package-level
// variables the module changes (excluded).
func (r *reader) outsideForm(name string) bool {
	if r.excluded[packageOf(name)] {
		return false
	}
	switch name {
	case "fmt.Errorf", "errors.New":
		return true
	case "context.Context.Err":
		return !r.moduleContext
	}
	return slices.Contains(argumentErrors, name)
}

// argumentErrors are the functions outside the module, and the methods of package-level
// variables of inert types outside it, whose error is built from their arguments alone and which
// use no package-level variable the module could change but through a package-level variable the
// census checks (readOutside): each carries no error a writer maps where every argument is inert
// (program.Inert). http.Get is none, since it runs http.DefaultClient's transport.
var argumentErrors = []string{
	"encoding/json.Marshal", "encoding/json.MarshalIndent", "encoding/json.Unmarshal",
	"encoding/json/v2.Marshal", "encoding/json/v2.Unmarshal",
	"strconv.Atoi", "strconv.ParseBool", "strconv.ParseFloat", "strconv.ParseInt", "strconv.ParseUint", "strconv.Unquote",
	"time.Parse", "time.ParseDuration", "time.ParseInLocation",
	"net/url.Parse", "net/url.ParseQuery", "net/url.ParseRequestURI", "net/url.PathUnescape", "net/url.QueryUnescape",
	"encoding/hex.Decode", "encoding/hex.DecodeString",
	"encoding/base64.StdEncoding.DecodeString", "encoding/base64.URLEncoding.DecodeString",
	"encoding/base64.RawStdEncoding.DecodeString", "encoding/base64.RawURLEncoding.DecodeString",
	"github.com/google/uuid.Parse",
	"net/netip.ParseAddr", "net/netip.ParseAddrPort", "net/netip.ParsePrefix",
}

// sentinel is where a package-level error variable's declared value comes from, read off its
// package's summary.
type sentinel struct {
	pkg  *program.Package
	from []program.Read
}

// readOutside reads what the forms that carry no mapped error rest on: the functions that change
// each package-level variable (Function.Assigns), the declared value of each sentinel, the
// packages outside the module the forms do not read (one a writer maps an error of, and one whose
// variables the module changes), the module's named types, and whether a type of a package of the
// program's non-test files implements context.Context with an Err of its own (Package.Contexts);
// the served pass reads the packages the server links besides (servedPass).
func (r *reader) readOutside() {
	r.excluded, r.assigners, r.sentinels, r.moduleTypes = map[string]bool{}, map[string][]*node{}, map[string]sentinel{}, map[string]*types.Named{}
	for _, pkg := range r.prog.Packages {
		for _, each := range pkg.Sentinels {
			r.sentinels[pkg.Strings[each.Var]] = sentinel{pkg: pkg, from: each.From}
		}
		r.moduleContext = r.moduleContext || len(pkg.Contexts) > 0
	}
	for _, n := range r.all {
		if n.fn == nil {
			continue
		}
		for _, variable := range n.fn.Function.Assigns {
			name := n.fn.Package.Strings[variable]
			if !slices.Contains(r.assigners[name], n) {
				r.assigners[name] = append(r.assigners[name], n)
			}
		}
	}
	for _, names := range []iter.Seq[string]{maps.Keys(r.mappedTypes), maps.Keys(r.mappedVars), maps.Keys(r.noRows), maps.Keys(r.assigners)} {
		for name := range names {
			if path := packageOf(name); !report.InModule(path) {
				r.excluded[path] = true
			}
		}
	}
	seen := map[*types.Package]bool{}
	var visit func(pkg *types.Package)
	visit = func(pkg *types.Package) {
		if seen[pkg] {
			return
		}
		seen[pkg] = true
		if report.InModule(pkg.Path()) {
			for _, name := range pkg.Scope().Names() {
				if object, ok := pkg.Scope().Lookup(name).(*types.TypeName); ok {
					if named, ok := object.Type().(*types.Named); ok {
						r.moduleTypes[objectKey(object)] = named
					}
				}
			}
		}
		for _, imported := range pkg.Imports() {
			visit(imported)
		}
	}
	visit(r.pass.Pkg)
}

// packageOf is the package path of name, "<path>.<name>…".
func packageOf(name string) string {
	slash := strings.LastIndex(name, "/") + 1
	if dot := strings.Index(name[slash:], "."); dot >= 0 {
		return name[:slash+dot]
	}
	return name
}

// sinkFaults are the faults of what the forms that carry no mapped error rest on: each function
// that changes a package-level variable of a package outside the module, each that assigns a
// sentinel a writer maps after its declaration, and each error writer that maps an error by other
// means than errors.Is, errors.As, == or a helper of the module, or whose fallback answers a
// refusal to an error none of its branches maps.
func (c *checker) sinkFaults() []finding {
	var faults []finding
	for _, name := range slices.Sorted(maps.Keys(c.assigners)) {
		_, mapped := c.mappedVars[name]
		_, refusal := c.refusalVars[name]
		short := strings.TrimPrefix(name, report.ModulePath+"/")
		for _, n := range c.assigners[name] {
			switch {
			case !report.InModule(packageOf(name)):
				faults = append(faults, c.findingAt(n, checkRule, "it changes "+short+", a package-level variable of a package outside the module: "+
					"the census reads that package's calls as carrying no error a writer maps only while the module keeps none of its state there"))
			case mapped || refusal || c.noRows[name]:
				faults = append(faults, c.findingAt(n, checkRule, "it assigns "+short+", a sentinel a writer maps, after its declaration: "+
					"the census follows the sentinel as the error it was declared with only while no function assigns it"))
			}
		}
	}
	for _, name := range c.errorWriters {
		for _, writer := range c.named[name] {
			index := slices.IndexFunc(writer.paramTypes, isErrorType)
			if !writer.api || writer.body == nil || index < 0 || index >= len(writer.params) {
				continue
			}
			param := writer.params[index]
			if how := c.otherMeans(writer, param); how != "" {
				faults = append(faults, c.findingAt(writer, checkRule, "it maps an error by other means than errors.Is, errors.As, == and a helper of the module ("+how+
					"): the census reads an error as carrying no mapped one only where each of its writers maps by those"))
			}
			var answer *types.Var
			for at, kind := range writer.paramTypes {
				if kind != nil && at < len(writer.params) && namedKey(kind) == "net/http.ResponseWriter" {
					answer = writer.params[at]
				}
			}
			var codes []code
			for _, each := range c.fallback(writer.body.List, c.decided(writer.body, param)) {
				if c.computes(each, answer) {
					continue
				}
				for _, written := range c.branchCodes(writer, each, 0, map[*node]bool{}) {
					if written.refuses() {
						codes = unionCodes(codes, []code{written})
					}
				}
			}
			if len(codes) > 0 {
				var texts []string
				for _, each := range sortedCodes(codes) {
					texts = append(texts, each.String())
				}
				faults = append(faults, c.findingAt(writer, checkRule, "its fallback answers "+strings.Join(texts, ", ")+" to an error none of its branches maps: "+
					"the census reads an error of the forms that carry no mapped error as no refusal only at a writer whose fallback answers none"))
			}
		}
	}
	return faults
}

// otherMeans is how writer decides on its error param other than by errors.Is or errors.As, an ==
// or != against nil or a package-level variable, or a call of a function of the module, in a
// condition of an if or a switch, or a type switch over a type it cannot name; "" where it does
// not.
func (r *reader) otherMeans(writer *node, param *types.Var) string {
	info := r.pass.TypesInfo
	how := ""
	judge := func(condition ast.Node) {
		var stack []ast.Node
		ast.Inspect(condition, func(visited ast.Node) bool {
			if visited == nil {
				stack = stack[:len(stack)-1]
				return true
			}
			if ident, ok := visited.(*ast.Ident); ok && info.Uses[ident] == param && how == "" && len(stack) > 0 {
				parent := stack[len(stack)-1]
				for index := len(stack) - 1; index > 0; index-- {
					if _, paren := stack[index].(*ast.ParenExpr); !paren {
						break
					}
					parent = stack[index-1]
				}
				if !r.decidesBy(parent, ident) {
					how = types.ExprString(parent.(ast.Expr))
				}
			}
			stack = append(stack, visited)
			return true
		})
	}
	ast.Inspect(writer.body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.IfStmt:
			judge(x.Cond)
		case *ast.SwitchStmt:
			if x.Tag != nil {
				judge(x.Tag)
			}
			for _, clause := range x.Body.List {
				for _, each := range clause.(*ast.CaseClause).List {
					judge(each)
				}
			}
		case *ast.TypeSwitchStmt:
			for _, clause := range x.Body.List {
				for _, each := range clause.(*ast.CaseClause).List {
					t := info.TypeOf(each)
					if pointer, ok := t.(*types.Pointer); ok {
						t = pointer.Elem()
					}
					if _, named := t.(*types.Named); how == "" && (!named || types.IsInterface(t)) && !info.Types[each].IsNil() {
						how = "a type switch case " + types.ExprString(each)
					}
				}
			}
		}
		return true
	})
	return how
}

// decidesBy reports whether parent, the expression that holds ident, the writer's error, decides
// by a mapping the census reads: an argument of errors.Is or errors.As, or of a function of the
// module, or an operand of == or != against nil or a package-level variable.
func (r *reader) decidesBy(parent ast.Node, ident *ast.Ident) bool {
	switch x := parent.(type) {
	case *ast.CallExpr:
		if slices.Contains(x.Args, ast.Expr(ident)) || slices.ContainsFunc(x.Args, func(argument ast.Expr) bool { return ast.Unparen(argument) == ident }) {
			fn := r.calledFunc(x)
			return fn != nil && fn.Pkg() != nil && ((fn.Pkg().Path() == "errors" && (fn.Name() == "Is" || fn.Name() == "As")) || report.InModule(fn.Pkg().Path()))
		}
	case *ast.BinaryExpr:
		if x.Op != token.EQL && x.Op != token.NEQ {
			return false
		}
		other := x.Y
		if ast.Unparen(x.Y) == ident {
			other = x.X
		}
		if r.pass.TypesInfo.Types[other].IsNil() {
			return true
		}
		variable := r.objectVar(other)
		return variable != nil && packageLevel(variable)
	}
	return false
}

// decided is param, a writer's error, and each local the writer's body assigns from a call that
// decides on one of those by a mapping the census reads (decidesBy), such as documentCode and
// documentError of `documentCode, documentError := documentErrorCode(err)`: a test of one of
// them is a test of the error.
func (r *reader) decided(body *ast.BlockStmt, param *types.Var) map[*types.Var]bool {
	info := r.pass.TypesInfo
	decided := map[*types.Var]bool{param: true}
	ast.Inspect(body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.AssignStmt:
			if len(x.Rhs) != 1 {
				return true
			}
			c, ok := ast.Unparen(x.Rhs[0]).(*ast.CallExpr)
			if !ok || !slices.ContainsFunc(c.Args, func(argument ast.Expr) bool {
				ident, ok := ast.Unparen(argument).(*ast.Ident)
				variable, _ := info.Uses[ident].(*types.Var)
				return ok && decided[variable] && r.decidesBy(c, ident)
			}) {
				return true
			}
			for _, target := range x.Lhs {
				if ident, ok := target.(*ast.Ident); ok {
					if variable, ok := info.ObjectOf(ident).(*types.Var); ok {
						decided[variable] = true
					}
				}
			}
		}
		return true
	})
	return decided
}

// computes reports whether statement, one of a writer's fallback, is an assignment or a
// declaration that does not name answer, the writer's http.ResponseWriter: it writes no status,
// and a code it computes is answered only by a later statement that hands it to a writer.
func (r *reader) computes(statement ast.Node, answer *types.Var) bool {
	switch statement.(type) {
	case *ast.AssignStmt, *ast.DeclStmt:
	default:
		return false
	}
	named := false
	ast.Inspect(statement, func(visited ast.Node) bool {
		if ident, ok := visited.(*ast.Ident); ok && answer != nil && r.pass.TypesInfo.Uses[ident] == answer {
			named = true
		}
		return !named
	})
	return !named
}

// fallback is each statement of a writer's statements that runs for an error none of its branches
// maps: each but an if or a switch that tests one of decided (in its init or its condition), of
// which its else and its default clause, up to a return.
func (r *reader) fallback(statements []ast.Stmt, decided map[*types.Var]bool) []ast.Node {
	info := r.pass.TypesInfo
	tests := func(condition ast.Node) bool {
		found := false
		ast.Inspect(condition, func(visited ast.Node) bool {
			if ident, ok := visited.(*ast.Ident); ok {
				if variable, ok := info.Uses[ident].(*types.Var); ok && decided[variable] {
					found = true
				}
			}
			return !found
		})
		return found
	}
	var nodes []ast.Node
	for _, statement := range statements {
		switch x := statement.(type) {
		case *ast.IfStmt:
			if !tests(x.Cond) && (x.Init == nil || !tests(x.Init)) {
				nodes = append(nodes, x)
				continue
			}
			switch otherwise := x.Else.(type) {
			case *ast.BlockStmt:
				nodes = append(nodes, r.fallback(otherwise.List, decided)...)
			case *ast.IfStmt:
				nodes = append(nodes, r.fallback([]ast.Stmt{otherwise}, decided)...)
			}
		case *ast.SwitchStmt, *ast.TypeSwitchStmt:
			var body *ast.BlockStmt
			if each, ok := x.(*ast.SwitchStmt); ok {
				body = each.Body
			} else {
				body = x.(*ast.TypeSwitchStmt).Body
			}
			for _, clause := range body.List {
				if each := clause.(*ast.CaseClause); each.List == nil {
					nodes = append(nodes, r.fallback(each.Body, decided)...)
				}
			}
		case *ast.ReturnStmt:
			return append(nodes, x)
		default:
			nodes = append(nodes, statement)
		}
	}
	return nodes
}
