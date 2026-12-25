package capabilitycensus

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
)

type value struct {
	kind          program.ReadKind
	number        int
	result        int
	name          string
	call          *call
	at            token.Pos
	of            []value
	ended         bool
	cut           []string
	in            *node
	calledBack    bool
	sameRead      *node
	variadic      int
	callIn        *node
	field         *types.Var
	target, frame *node
	runner        *node
	runs          *call
	methods       []*node
	why           string
}

func (v value) forwarding() bool {
	return v.kind == program.ReadParam || v.kind == program.ReadParamCall || v.kind == program.ReadVariadic || v.kind == program.ReadRowParam
}

type statusSite struct {
	at    token.Pos
	held  program.Pos
	name  string
	reads []value
	key   SiteKey
}

type forward struct {
	param  int
	code   bool
	status int
}

func statusFrom(v value) int {
	switch v.kind {
	case program.ReadConstant:
		return v.number
	case program.ReadParam:
		return -(v.number + 1)
	}
	return 0
}

type sinkTable struct {
	answerers map[string]string
	readers   map[string]StatusReader
	noStatus  map[string]string
	serveHTTP map[SiteKey]string
}

func (r *reader) sinkOf(n *node) *program.Sink {
	if sink, ok := r.sinks[n]; ok {
		return sink
	}
	var sig *types.Signature
	switch {
	case n.object != nil:
		sig = n.object.Signature()
	case n.lit != nil:
		sig, _ = r.pass.TypesInfo.TypeOf(n.lit).(*types.Signature)
	}
	sink := program.NewSink(r.pass.TypesInfo, n.body, sig)
	sink.ReadBodies(func(fn *types.Func) *ast.BlockStmt {
		if declared := r.byObject[fn]; declared != nil {
			return declared.body
		}
		return nil
	})
	r.sinks[n] = sink
	return sink
}

func (r *reader) origin(n *node, o program.Origin) value {
	v := value{kind: o.Kind, number: o.Value, result: o.Result, name: o.Name, at: o.At, ended: o.Ended, variadic: o.Variadic}
	if o.Call != nil {
		if v.call = n.callAt(o.Call); v.call == nil {
			v.callIn, v.call = r.heldCall(n, o.Call)
			if v.callIn != nil && !enters(n, v.callIn) {
				return value{kind: program.ReadUnread, name: detachedCall}
			}
		}
	}
	switch o.Kind {
	case program.ReadFunc:
		if target := r.passedFunction(n, o.Expr); target != nil {
			return value{kind: program.ReadFunc, target: target}
		}
		if method, ok := r.methodValue(o.Expr); ok {
			return method
		}
		return value{kind: program.ReadUnread, name: "function the census holds none of"}
	case program.ReadCapture:
		return r.captured(n, o.Var, o.Elements)
	case program.ReadStored:
		if o.Var == nil {
			return value{kind: program.ReadStored, name: o.Name}
		}
		if key := r.keyer.Key(o.Var.Origin()); key != "" {
			return value{kind: program.ReadStored, name: key}
		}
		return value{kind: program.ReadUnread, name: "stored " + o.Var.Name()}
	case program.ReadUnread:
		if o.Var != nil && o.Var.IsField() {
			return value{kind: program.ReadField, name: o.Name, field: o.Var}
		}
	}
	for _, each := range o.Of {
		v.of = append(v.of, r.origin(n, each))
	}
	if v.kind == program.ReadArgument {
		v.name, v.methods, v.why = r.passedSyntax(o.Expr, o.Elements)
	}
	if v.kind == program.ReadResult && v.name == "" && v.call == nil {
		return value{kind: program.ReadUnread, name: "call of no function the census holds"}
	}
	return r.pinned(n, v)
}

func (r *reader) read(n *node, read program.Read) value {
	switch read.Kind {
	case program.ReadFunc:
		if read.Interface > 0 {
			held := n.fn.Package.Interfaces[read.Interface-1]
			methods, why := r.implementedBy(held.Key, held.Name, 1, r.prog.Implementers(n.fn.Package, read.Interface, read.Value))
			return value{kind: program.ReadFunc, name: held.Name, methods: methods, why: why}
		}
		fn := r.prog.Function(n.fn.Package, read.Value)
		if target := r.nodes[fn]; target != nil {
			return value{kind: program.ReadFunc, target: target}
		}
		if fn == nil {
			inert := value{kind: program.ReadInert}
			if refs := n.fn.Package.Refs; read.Value < 0 && -read.Value <= len(refs) {
				inert.name = refs[-read.Value-1].Path + "." + refs[-read.Value-1].Name
			}
			return inert
		}
		return value{kind: program.ReadUnread, name: "function the census holds none of"}
	case program.ReadCapture:
		frame := r.nodes[r.prog.Function(n.fn.Package, read.Value)]
		if frame == nil || frame.fn == nil {
			return value{kind: program.ReadUnread, name: "capture the census holds no frame of"}
		}
		v := value{kind: program.ReadCapture, frame: frame}
		for _, each := range read.Of {
			v.of = append(v.of, r.read(frame, each))
		}
		return v
	}
	v := value{kind: read.Kind, number: read.Value, result: read.Result, name: n.fn.Package.Strings[read.Name], ended: read.Ended, variadic: read.Variadic}
	holder := n
	if read.In > 0 {
		if holder = r.nodes[r.prog.Function(n.fn.Package, read.In)]; holder == nil || holder.fn == nil {
			return value{kind: program.ReadUnread, name: "call of no function the census holds"}
		}
		if !enters(n, holder) {
			return value{kind: program.ReadUnread, name: detachedCall}
		}
		v.callIn = holder
	}
	if read.Call > 0 && read.Call <= len(holder.fn.Calls) {
		site := holder.fn.Calls[read.Call-1]
		for _, c := range holder.calls {
			if c.site == site {
				v.call = c
			}
		}
	}
	for _, each := range read.Of {
		v.of = append(v.of, r.read(n, each))
	}
	if v.kind == program.ReadArgument {
		v.methods, v.why = r.passedRead(n.fn.Package, read)
	}
	if v.kind == program.ReadResult && v.name == "" && v.call == nil {
		return value{kind: program.ReadUnread, name: "call of no function the census holds"}
	}
	return r.pinned(n, v)
}

func (r *reader) heldCall(n *node, expression *ast.CallExpr) (*node, *call) {
	if n.body == nil || expression.Pos() < n.body.Pos() || expression.End() > n.body.End() {
		return nil, nil
	}
	var holder *node
	var found *call
	ast.Inspect(n.body, func(visited ast.Node) bool {
		lit, ok := visited.(*ast.FuncLit)
		switch {
		case found != nil:
			return false
		case !ok:
			return true
		case expression.Pos() < lit.Pos() || expression.End() > lit.End():
			return false
		}
		if each := r.byLit[lit]; each != nil {
			if c := each.callAt(expression); c != nil {
				holder, found = each, c
			}
		}
		return true
	})
	return holder, found
}

const detachedCall = "call of a function literal run apart"

func enters(n, lit *node) bool {
	for _, each := range n.literals {
		if each == lit || enters(each, lit) {
			return true
		}
	}
	return false
}

func (r *reader) pinned(n *node, v value) value {
	if v.kind != program.ReadNotFound || v.name == "" {
		return v
	}
	pin, built := r.builtHash(n, v)
	if !built {
		pin = v.name
	}
	_, builtStop := r.built[n.name][pin]
	_, oneRow := r.oneRow[n.name][pin]
	_, sameRead := r.sameRead[n.name][pin]
	switch {
	case built && builtStop:
	case !built && oneRow && slices.ContainsFunc(r.rowStatements(n), func(each program.StatementPin) bool { return each.Hash == pin && each.OneRow }):
	case sameRead:
		v.sameRead = n
	default:
		return v
	}
	v.kind = program.ReadDatabase
	return v
}

func (r *reader) statusSites(n *node) []statusSite {
	if sites, ok := r.statuses[n]; ok {
		return sites
	}
	var sites []statusSite
	add := func(site statusSite) {
		form := site.name[strings.LastIndex(site.name, ".")+1:]
		if site.name == "" {
			form = "WriteHeader"
		}
		ordinal := 1
		for _, held := range sites {
			if held.key.Form == form {
				ordinal++
			}
		}
		site.key = SiteKey{Function: n.name, Form: form, Ordinal: ordinal}
		sites = append(sites, site)
	}
	switch {
	case n.api:
		for _, each := range r.sinkOf(n).Sites() {
			site := statusSite{at: each.At, name: each.Name}
			for _, read := range each.Reads {
				site.reads = append(site.reads, r.origin(n, read))
			}
			add(site)
		}
	case n.fn != nil:
		for _, each := range n.fn.Function.Census {
			if each.Kind != program.WritesStatus {
				continue
			}
			site := statusSite{held: each.At, name: n.fn.Package.Strings[each.Name]}
			for _, read := range each.Status {
				site.reads = append(site.reads, r.read(n, read))
			}
			add(site)
		}
	}
	r.statuses[n] = sites
	return sites
}

func (r *reader) atSite(n *node, c *call) bool {
	return slices.ContainsFunc(r.statusSites(n), func(site statusSite) bool {
		if c.expr != nil {
			return site.at == c.expr.Pos()
		}
		return c.site != nil && site.held == c.site.Call.At
	})
}

func (r *reader) returnsOf(n *node, index int) []value {
	switch {
	case n.api:
		for _, returned := range r.sinkOf(n).Returns() {
			if returned.Result == index {
				var from []value
				for _, origin := range returned.From {
					from = append(from, r.origin(n, origin))
				}
				return from
			}
		}
	case n.fn != nil:
		for _, returned := range n.fn.Function.Returns {
			if returned.Result == index {
				var from []value
				for _, read := range returned.From {
					from = append(from, r.read(n, read))
				}
				return from
			}
		}
	default:
		return []value{{kind: program.ReadUnread, name: "result the census reads nothing of"}}
	}
	return []value{{kind: program.ReadNil}}
}

func (r *reader) argument(n *node, c *call, index int) []value {
	unread := []value{{kind: program.ReadUnread, name: "argument the census reads nothing of"}}
	if !n.api {
		if c.site == nil {
			return unread
		}
		at := slices.IndexFunc(c.site.Call.Errors, func(each program.ArgFrom) bool { return each.Index == index })
		if at < 0 {
			return unread
		}
		var values []value
		for _, read := range c.site.Call.Errors[at].From {
			values = append(values, r.read(n, read))
		}
		return values
	}
	if c.expr == nil {
		return unread
	}
	sink := r.sinkOf(n)
	var origins []program.Origin
	switch inner := sink.Spread(c.expr); {
	case inner != nil:
		origins = sink.ResultOrigins(inner, index)
	case index >= len(c.expr.Args) || c.expr.Ellipsis.IsValid() && index >= len(c.expr.Args)-1:
		return unread
	default:
		origins = sink.Origins(c.expr.Args[index])
	}
	var values []value
	for _, origin := range origins {
		values = append(values, r.origin(n, origin))
	}
	return values
}

func (r *reader) readErrorForwards() {
	for _, name := range r.errorWriters {
		for _, writer := range r.named[name] {
			if index := slices.IndexFunc(writer.paramTypes, isErrorType); writer.api && index >= 0 {
				r.errorForwards[writer] = []value{{kind: program.ReadParam, number: index}}
			}
		}
	}
	for changed := true; changed; {
		changed = false
		for _, n := range r.all {
			if !n.api || slices.Contains(r.errorWriters, n.name) {
				continue
			}
			held := r.errorForwards[n]
			for _, c := range n.calls {
				for _, leaf := range r.handed(n, c) {
					if !leaf.forwarding() {
						continue
					}
					f := value{kind: leaf.kind, number: leaf.number, result: leaf.result, ended: leaf.ended, cut: slices.Sorted(slices.Values(leaf.cut))}
					if !slices.ContainsFunc(held, f.sameForward) {
						held = append(held, f)
					}
				}
			}
			if len(held) > len(r.errorForwards[n]) {
				r.errorForwards[n], changed = held, true
			}
		}
	}
}

func (v value) sameForward(other value) bool {
	return v.kind == other.kind && v.number == other.number && v.result == other.result && v.ended == other.ended && slices.Equal(v.cut, other.cut)
}

type handedKey struct {
	n       *node
	c       *call
	forward valueKey
}

func (r *reader) handed(n *node, c *call) []value {
	var leaves []value
	for _, callee := range c.callees {
		for _, f := range r.errorForwards[callee] {
			key := handedKey{n: n, c: c, forward: f.valueKey()}
			got, read := r.handedRead[key]
			if !read {
				got = uniqueValues(r.mapAt(n, c, f, map[followKey]bool{}))
				r.handedRead[key] = got
			}
			leaves = append(leaves, got...)
		}
	}
	return leaves
}

func (r *reader) leavesAt(n *node, c *call) []value {
	leaves, read := r.errorLeaves[c]
	if !read {
		leaves = r.handed(n, c)
		r.errorLeaves[c] = leaves
	}
	return leaves
}

func (r *reader) errorCodes(leaf value) []code {
	if r.carriesNone(leaf.kind, leaf.name, leaf.number, map[string]bool{}) {
		return nil
	}
	return []code{unreadable}
}

func unreadText(leaf value) string {
	switch leaf.kind {
	case program.ReadBuilt:
		return "built " + leaf.name
	case program.ReadVar:
		return "var " + leaf.name
	case program.ReadOutside:
		return "call " + leaf.name + " error"
	}
	if leaf.name == "" {
		return "value"
	}
	return leaf.name
}

type answeredRead struct {
	at  token.Pos
	by  *node
	cut []string
}

func (r *reader) readAnswered() {
	if len(r.notFound) == 0 {
		return
	}
	for _, n := range r.all {
		if !n.api {
			continue
		}
		for _, c := range n.calls {
			for _, leaf := range r.leavesAt(n, c) {
				if leaf.sameRead != nil {
					r.sameReadBy[leaf.sameRead] = append(r.sameReadBy[leaf.sameRead], answeredRead{at: leaf.at, by: n, cut: leaf.cut})
				}
				if leaf.kind != program.ReadNotFound {
					continue
				}
				reads := r.answered[leaf.in]
				if index := slices.IndexFunc(reads, func(read answeredRead) bool { return read.at == leaf.at && read.by == n }); index >= 0 {
					reads[index].cut = slices.DeleteFunc(slices.Clone(reads[index].cut), func(route string) bool { return !slices.Contains(leaf.cut, route) })
					continue
				}
				r.answered[leaf.in] = append(reads, answeredRead{at: leaf.at, by: n, cut: leaf.cut})
			}
		}
	}
}

func (r *reader) readNoRows(files []*ast.File) {
	r.noRows = map[string]bool{notFoundName: true}
	sink := program.NewSink(r.pass.TypesInfo, &ast.BlockStmt{}, nil)
	for changed := true; changed; {
		changed = false
		for _, file := range files {
			for _, declared := range file.Decls {
				general, ok := declared.(*ast.GenDecl)
				if !ok || general.Tok != token.VAR {
					continue
				}
				for _, spec := range general.Specs {
					valueSpec, ok := spec.(*ast.ValueSpec)
					if !ok || len(valueSpec.Names) != len(valueSpec.Values) {
						continue
					}
					for index, name := range valueSpec.Names {
						variable, ok := r.pass.TypesInfo.Defs[name].(*types.Var)
						if !ok || r.noRows[objectKey(variable)] || !isErrorType(variable.Type()) {
							continue
						}
						origins := sink.Origins(valueSpec.Values[index])
						if len(origins) > 0 && !slices.ContainsFunc(origins, func(o program.Origin) bool { return !r.originNoRows(o) }) {
							r.noRows[objectKey(variable)], changed = true, true
						}
					}
				}
			}
		}
	}
}

func (r *reader) originNoRows(o program.Origin) bool {
	switch o.Kind {
	case program.ReadVar:
		return r.noRows[o.Name]
	case program.ReadEither:
		return !slices.ContainsFunc(o.Of, func(each program.Origin) bool { return !r.originNoRows(each) })
	}
	return false
}

func (r *reader) sinkMade(n *node) []made {
	var refusals []made
	add := func(at token.Pos, codes []code, read bool, cut []string, by *node) {
		var kept []code
		for _, each := range codes {
			if each.refuses() || each.redirects() {
				kept = unionCodes(kept, []code{each})
			}
		}
		if len(kept) == 0 {
			return
		}
		for index, held := range refusals {
			if held.at == at && held.read == read && slices.Equal(held.cut, cut) && held.by == by {
				refusals[index].codes = unionCodes(held.codes, kept)
				return
			}
		}
		refusals = append(refusals, made{at: at, codes: kept, param: -1, sink: true, read: read, cut: cut, by: by})
	}
	for _, site := range r.statusSites(n) {
		codes, _ := r.siteWrites(n, site)
		add(site.at, codes, false, nil, nil)
	}
	for _, c := range n.calls {
		at := token.NoPos
		if c.expr != nil {
			at = c.expr.Pos()
		}
		if !r.atSite(n, c) {
			var codes []code
			for _, callee := range c.callees {
				for _, f := range r.forwards[callee] {
					more, _ := r.passedTo(n, c, f)
					codes = unionCodes(codes, more)
				}
			}
			add(at, codes, false, nil, nil)
		}
		if n.api {
			for _, leaf := range r.leavesAt(n, c) {
				cut := slices.Sorted(slices.Values(leaf.cut))
				codes := r.errorCodes(leaf)
				if leaf.calledBack {
					codes = unionCodes(codes, r.madeCodes(leaf))
				}
				add(at, codes, false, cut, nil)
			}
		}
	}
	for _, read := range r.answered[n] {
		add(read.at, r.notFound, true, slices.Sorted(slices.Values(read.cut)), read.by)
	}
	return refusals
}

func (r *reader) madeCodes(leaf value) []code {
	switch leaf.kind {
	case program.ReadVar:
		return r.refusalVars[leaf.name]
	case program.ReadBuilt:
		return r.mappedTypes[leaf.name]
	}
	return nil
}

func (r *reader) stopReturns(n *node) map[string]int {
	items := map[string]int{}
	for _, leaf := range r.returnedLeaves(n) {
		if !leaf.forwarding() && len(r.errorCodes(leaf)) > 0 {
			items[leaf.in.name+" returns "+unreadText(leaf)] = 1
		}
	}
	return items
}

func (r *reader) returnedNotFounds(n *node) map[readPlace]bool {
	places := map[readPlace]bool{}
	for _, leaf := range r.returnedLeaves(n) {
		if leaf.kind == program.ReadNotFound || leaf.kind == program.ReadRowParam {
			places[readPlace{leaf.in, leaf.at}] = true
		}
	}
	return places
}

func (r *reader) returnedLeaves(n *node) []value {
	var results []int
	switch {
	case n.api:
		var signature *types.Signature
		if n.object != nil {
			signature = n.object.Signature()
		} else if n.lit != nil {
			signature, _ = r.pass.TypesInfo.TypeOf(n.lit).(*types.Signature)
		}
		if signature != nil {
			for index := range signature.Results().Len() {
				if isErrorType(signature.Results().At(index).Type()) {
					results = append(results, index)
				}
			}
		}
	case n.fn != nil:
		for _, returned := range n.fn.Function.Returns {
			results = append(results, returned.Result)
		}
	}
	var leaves []value
	for _, index := range results {
		for _, from := range r.returnsOf(n, index) {
			leaves = append(leaves, r.follow(n, from, map[followKey]bool{})...)
		}
	}
	return leaves
}
