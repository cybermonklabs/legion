package capabilitycensus

import (
	"go/ast"
	"go/token"
	"go/types"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
)

// What a WritesStatus site writes: the codes it refuses with, and the parameters of its function
// whose status or code it forwards to each call of the function, one hop at a time; and the
// faults of the ServeHTTP calls the census table names.

// writtenStatus is what v, a status a WritesStatus site of n writes, writes: the codes it refuses
// with, and the parameters of n it forwards.
func (r *reader) writtenStatus(n *node, v value) ([]code, []forward) {
	switch v.kind {
	case program.ReadNone:
		return nil, nil
	case program.ReadConstant:
		if v.number >= http.StatusMultipleChoices && v.number < http.StatusInternalServerError {
			return []code{{status: v.number}}, nil
		}
		return nil, nil
	case program.ReadParam:
		return nil, []forward{{param: v.number}}
	case program.ReadCodeStatus:
		return r.writtenCode(n, v.of[0], 0)
	case program.ReadResult:
		if _, answers := r.sinkTable.answerers[v.name]; answers && len(v.of) == 2 {
			return r.writtenCode(n, v.of[0], statusFrom(v.of[1]))
		}
		return r.returnedStatus(n, v.call, v.number)
	case program.ReadField:
		if r.replayed[v.name] {
			return nil, nil
		}
	case program.ReadEither:
		var codes []code
		var forwards []forward
		for _, each := range v.of {
			more, passed := r.writtenStatus(n, each)
			codes, forwards = unionCodes(codes, more), unionForwards(forwards, passed)
		}
		return codes, forwards
	}
	return []code{unreadable}, nil
}

// returnedStatus is what n writes off the status c, a call of a function of package api, returns
// as its result index: each of that function's returns there, read as a status, a parameter of its
// read at the call. A call of any other function, and one met again on the same path, is a status
// the census cannot read.
func (r *reader) returnedStatus(n *node, c *call, index int) ([]code, []forward) {
	callees := r.followed(c)
	if len(callees) != 1 || !callees[0].api || r.statusFollowing[c] {
		return []code{unreadable}, nil
	}
	r.statusFollowing[c] = true
	defer delete(r.statusFollowing, c)
	callee := callees[0]
	var codes []code
	var forwards []forward
	for _, origin := range r.sinkOf(callee).StatusReturns(index) {
		more, passed := r.writtenStatus(callee, r.origin(callee, origin))
		codes = unionCodes(codes, more)
		for _, f := range passed {
			more, onward := r.passedTo(n, c, f)
			codes, forwards = unionCodes(codes, more), unionForwards(forwards, onward)
		}
	}
	return codes, forwards
}

// readReplayed reads each struct field of package api that holds a status a ResponseWriter wrapper
// replays: one its WriteHeader method stores from its own parameter, unchanged. A status read off
// it is the one the handler wrote through the wrapper, which the handler's own site counts. Every
// other store to it must give a constant below 400, which refuses nothing; a store of anything
// else, a WritesStatus site of its own (program.StatusSite), is a status the census cannot read
// (replayStores, by where it stores).
func (r *reader) readReplayed(files []*ast.File) {
	info := r.pass.TypesInfo
	stored := map[string]bool{}
	broken := map[string][]token.Pos{}
	fieldOf := func(expression ast.Expr) string {
		selector, ok := ast.Unparen(expression).(*ast.SelectorExpr)
		if !ok {
			return ""
		}
		selection, ok := info.Selections[selector]
		if !ok || selection.Kind() != types.FieldVal {
			return ""
		}
		if name := namedKey(selection.Recv()); name != "" {
			return name + "." + selector.Sel.Name
		}
		return ""
	}
	judge := func(field string, at token.Pos, value ast.Expr, writer *types.Func) {
		if field == "" {
			return
		}
		if status := r.intConstant(value); info.Types[value].Value != nil && status < http.StatusBadRequest {
			return
		}
		if writer != nil {
			if variable := r.objectVar(value); variable != nil && writer.Signature().Params().Len() == 1 &&
				writer.Signature().Params().At(0) == variable {
				stored[field] = true
				return
			}
		}
		broken[field] = append(broken[field], at)
	}
	for _, file := range files {
		for _, declared := range file.Decls {
			fn, ok := declared.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				ast.Inspect(declared, func(each ast.Node) bool { return storeVisit(info, each, fieldOf, judge, nil) })
				continue
			}
			var writer *types.Func
			if object, ok := info.Defs[fn.Name].(*types.Func); ok && object.Name() == "WriteHeader" && object.Signature().Recv() != nil &&
				program.RespondsAsWriter(object.Signature().Recv().Type()) && !assignsParam(info, fn) {
				writer = object
			}
			ast.Inspect(fn.Body, func(visited ast.Node) bool {
				if literal, ok := visited.(*ast.FuncLit); ok {
					ast.Inspect(literal.Body, func(each ast.Node) bool { return storeVisit(info, each, fieldOf, judge, nil) })
					return false
				}
				return storeVisit(info, visited, fieldOf, judge, writer)
			})
		}
	}
	r.replayed = map[string]bool{}
	r.replayStores = map[token.Pos]bool{}
	for field := range stored {
		r.replayed[field] = true
		for _, at := range broken[field] {
			r.replayStores[at] = true
		}
	}
}

// storeVisit judges each store to a field visited makes, at the field it stores: an assignment, a
// keyed element of a struct literal, and, as no value it can judge, an increment and an address
// taken.
func storeVisit(info *types.Info, visited ast.Node, fieldOf func(ast.Expr) string, judge func(string, token.Pos, ast.Expr, *types.Func), writer *types.Func) bool {
	switch x := visited.(type) {
	case *ast.AssignStmt:
		for index, target := range x.Lhs {
			switch {
			case x.Tok != token.ASSIGN && x.Tok != token.DEFINE, len(x.Lhs) != len(x.Rhs):
				judge(fieldOf(target), target.Pos(), target, nil)
			default:
				judge(fieldOf(target), target.Pos(), x.Rhs[index], writer)
			}
		}
	case *ast.CompositeLit:
		if name := namedKey(info.TypeOf(x)); name != "" {
			if _, isStruct := info.TypeOf(x).Underlying().(*types.Struct); isStruct {
				for _, element := range x.Elts {
					if pair, ok := element.(*ast.KeyValueExpr); ok {
						if field, ok := pair.Key.(*ast.Ident); ok {
							judge(name+"."+field.Name, field.Pos(), pair.Value, nil)
						}
					}
				}
			}
		}
	case *ast.IncDecStmt:
		judge(fieldOf(x.X), x.X.Pos(), x.X, nil)
	case *ast.UnaryExpr:
		if x.Op == token.AND {
			judge(fieldOf(x.X), x.X.Pos(), x.X, nil)
		}
	}
	return true
}

// assignsParam reports whether fn's body assigns a parameter of its own or takes its address.
func assignsParam(info *types.Info, fn *ast.FuncDecl) bool {
	object, ok := info.Defs[fn.Name].(*types.Func)
	if !ok {
		return true
	}
	params := object.Signature().Params()
	assigned := false
	ast.Inspect(fn.Body, func(visited ast.Node) bool {
		var targets []ast.Expr
		switch x := visited.(type) {
		case *ast.AssignStmt:
			targets = x.Lhs
		case *ast.IncDecStmt:
			targets = []ast.Expr{x.X}
		case *ast.UnaryExpr:
			if x.Op == token.AND {
				targets = []ast.Expr{x.X}
			}
		}
		for _, target := range targets {
			if ident, ok := ast.Unparen(target).(*ast.Ident); ok {
				for index := range params.Len() {
					assigned = assigned || info.Uses[ident] == params.At(index)
				}
			}
		}
		return !assigned
	})
	return assigned
}

// writtenCode is what v, a code whose status n writes, writes, with status the status of a code
// whose status is the call's (statusFrom).
func (r *reader) writtenCode(n *node, v value, status int) ([]code, []forward) {
	if v.kind == program.ReadNone {
		return []code{unreadable}, nil
	}
	var codes []code
	var forwards []forward
	for _, leaf := range r.follow(n, v, map[followKey]bool{}) {
		switch leaf.kind {
		case program.ReadNil:
		case program.ReadParam:
			forwards = unionForwards(forwards, []forward{{param: leaf.number, code: true, status: status}})
		case program.ReadCode:
			each, ok := r.codes[leaf.name]
			if !ok {
				codes = unionCodes(codes, []code{unreadable})
				continue
			}
			if each.status == 0 && status > 0 {
				each.status = status
			}
			codes = unionCodes(codes, []code{each})
		default:
			codes = unionCodes(codes, []code{unreadable})
		}
	}
	return codes, forwards
}

func unionForwards(forwards, more []forward) []forward {
	for _, each := range more {
		if !slices.Contains(forwards, each) {
			forwards = append(forwards, each)
		}
	}
	return forwards
}

// siteWrites is what a WritesStatus site of n writes. A store to a field a wrapper replays writes
// a status it cannot read where readReplayed says so; a store to any other field writes nothing.
func (r *reader) siteWrites(n *node, site statusSite) ([]code, []forward) {
	if site.name == "" {
		return r.writtenStatus(n, site.reads[0])
	}
	if field, store := strings.CutPrefix(site.name, "store "); store {
		if r.replayed[field] && r.replayStores[site.at] {
			return []code{unreadable}, nil
		}
		return nil, nil
	}
	if _, none := r.sinkTable.noStatus[site.name]; none {
		return nil, nil
	}
	if reader, ok := r.sinkTable.readers[site.name]; ok {
		var codes []code
		var forwards []forward
		if reader.Argument >= 0 && reader.Argument < len(site.reads) {
			codes, forwards = r.writtenStatus(n, site.reads[reader.Argument])
		}
		for _, status := range reader.Statuses {
			codes = unionCodes(codes, []code{{status: status}})
		}
		return codes, forwards
	}
	if _, named := r.sinkTable.serveHTTP[site.key]; named && site.key.Form == "ServeHTTP" {
		return nil, nil
	}
	return []code{unreadable}, nil
}

// passedTo is what n writes at c, a call of a function that forwards f: the codes it refuses with
// at the call, and the parameters of its own it forwards on.
func (r *reader) passedTo(n *node, c *call, f forward) ([]code, []forward) {
	var args []ast.Expr
	if n.api && c.expr != nil && !c.expr.Ellipsis.IsValid() {
		args = c.expr.Args
	}
	return r.passedArgs(n, args, f)
}

// passedArgs is passedTo for a call, with its arguments args (none for a call the census reads no
// argument of). A code read off the value a constructor returned in n is the constructor's
// refusal, which n already makes at the constructor's call (classify).
func (r *reader) passedArgs(n *node, args []ast.Expr, f forward) ([]code, []forward) {
	if f.param >= len(args) {
		return []code{unreadable}, nil
	}
	sink := r.sinkOf(n)
	if !f.code {
		return r.writtenStatus(n, r.origin(n, sink.StatusOf(args[f.param])))
	}
	if n.api && r.classify(n, args[f.param]).skip {
		return nil, nil
	}
	status := f.status
	if f.status < 0 {
		status = 0
		if at := -f.status - 1; at < len(args) {
			status = statusFrom(r.origin(n, sink.StatusOf(args[at])))
		}
	}
	return r.writtenCode(n, r.origin(n, sink.CodeOf(args[f.param])), status)
}

// readForwards reads, for each function, the statuses and the codes its parameters hold that it
// writes: at a WritesStatus site of its own, or passed to a function that forwards them on. A
// call that is a WritesStatus site of its own reads its status there, so the functions it runs
// add nothing to it.
func (r *reader) readForwards() {
	for changed := true; changed; {
		changed = false
		for _, n := range r.all {
			held := r.forwards[n]
			for _, site := range r.statusSites(n) {
				_, forwards := r.siteWrites(n, site)
				held = unionForwards(held, forwards)
			}
			for _, c := range n.calls {
				if r.atSite(n, c) {
					continue
				}
				for _, callee := range c.callees {
					for _, f := range r.forwards[callee] {
						_, forwards := r.passedTo(n, c, f)
						held = unionForwards(held, forwards)
					}
				}
			}
			if len(held) > len(r.forwards[n]) {
				r.forwards[n], changed = held, true
			}
		}
	}
}

// staleServeHTTP is the fault of each call Census.ServeHTTP names that the program does not hold:
// a function it does not hold, or one with no ServeHTTP site of that ordinal.
func (c *checker) staleServeHTTP(table Census) []finding {
	var faults []finding
	for key := range table.ServeHTTP {
		held := false
		for _, n := range c.named[key.Function] {
			held = held || slices.ContainsFunc(c.statusSites(n), func(site statusSite) bool { return site.key == key })
		}
		if !held {
			faults = append(faults, c.staleAt(key.Function, checkStop, "Census.ServeHTTP names its ServeHTTP call "+strconv.Itoa(key.Ordinal)+
				", which it does not make: point the entry at the call it names"))
		}
	}
	slices.SortFunc(faults, func(x, y finding) int { return strings.Compare(x.message, y.message) })
	return faults
}
