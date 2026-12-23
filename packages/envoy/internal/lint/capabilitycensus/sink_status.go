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

func (r *reader) passedTo(n *node, c *call, f forward) ([]code, []forward) {
	var args []ast.Expr
	if n.api && c.expr != nil && !c.expr.Ellipsis.IsValid() {
		args = c.expr.Args
	}
	return r.passedArgs(n, args, f)
}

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
