package capabilitycensus

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"go/ast"
	"go/printer"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

const bindingStopAdvice = "; take the entry out of Stops in internal/dispatch/api/capability_census*.go (BindingStops), or change the write so that the claim holds"

type bindingWalk struct {
	bound binding
	walk  *walk
	left  map[*node]BindingKey
}

type transition struct {
	key    BindingKey
	stop   BindingStop
	named  *types.Named
	fields map[*types.Var]bool
}

type built struct {
	values    map[*node]bool
	builders  map[*node]bool
	returners map[*node]bool
	variables map[*types.Var]*node
	faults    []string
}

func newBuilt() *built {
	return &built{values: map[*node]bool{}, builders: map[*node]bool{}, returners: map[*node]bool{}, variables: map[*types.Var]*node{}}
}

func (r *run) bindingWalks(route string, handler *node, bindings []binding, stops map[BindingKey]BindingStop, used map[BindingKey]bool) ([]bindingWalk, []finding) {
	var walks []bindingWalk
	var faults []finding
	var code *builtCode
	planned := map[*walk][]transition{}
	for _, bound := range bindings {
		judge := bound.judge.function()
		left := map[*node]BindingKey{}
		var plans []transition
		for _, key := range slices.SortedFunc(maps.Keys(stops), compareBindingKeys) {
			if key.Route != route || key.Judge != judge {
				continue
			}
			used[key] = true
			plan, why := r.transitionOf(key, stops[key])
			if why == "" && !bound.paired {
				why = "the census cannot pair this judge with a branch of the write, so it cannot tell which transition the branch builds"
			}
			if why != "" {
				faults = append(faults, r.c.findingAt(bound.judge, checkStop, bindingStopText(key)+why+bindingStopAdvice))
				continue
			}
			leaves := newBuilt()
			for _, n := range r.c.named[key.Leaves] {
				r.handedBy(n, plan, leaves)
			}
			if len(leaves.values) == 0 {
				faults = append(faults, r.c.findingAt(bound.judge, checkStop, bindingStopText(key)+key.Leaves+" hands no executor a "+
					plan.named.Obj().Name()+" that stores a function the census can name"+bindingStopAdvice))
				continue
			}
			for n := range leaves.values {
				left[n] = key
			}
			plans = append(plans, plan)
		}
		w := r.bindingWalk(route, handler, bound, left)
		walks = append(walks, bindingWalk{bound: bound, walk: w, left: left})
		planned[w] = plans
	}
	for index, each := range walks {
		tried := triedBy(each.walk)
		for _, plan := range planned[each.walk] {
			if code == nil {
				code = newBuiltCode(r.c.prog)
			}
			faults = append(faults, r.bindingStopFaults(code, handler, each, plan, tried)...)
		}
		for _, n := range slices.SortedFunc(maps.Keys(each.left), func(x, y *node) int { return strings.Compare(x.name, y.name) }) {
			if !tried[n] {
				continue
			}
			reached := false
			for other, held := range walks {
				reached = reached || (other != index && held.walk.visited[n])
			}
			if !reached {
				faults = append(faults, r.c.findingAt(each.bound.judge, checkStop, bindingStopText(each.left[n])+"it leaves out "+n.name+
					", which no other binding of the route reaches, so no judge would be held to the rules beneath it"+bindingStopAdvice))
			}
		}
	}
	return walks, faults
}

func (r *run) bindingWalk(route string, handler *node, bound binding, left map[*node]BindingKey) *walk {
	w := r.walkFrom(route)
	w.origins = []*node{handler}
	w.skips = map[*node][]span{handler: bound.write}
	w.stopsAt = map[*node]bool{}
	for n := range left {
		w.stopsAt[n] = true
	}
	w.walk(handler)
	return w
}

func triedBy(w *walk) map[*node]bool {
	tried := map[*node]bool{}
	for _, each := range w.edges {
		tried[each.callee] = true
	}
	for n := range w.visited {
		for _, literal := range n.literals {
			tried[literal] = true
		}
	}
	return tried
}

func (r *run) transitionOf(key BindingKey, stop BindingStop) (transition, string) {
	plan := transition{key: key, stop: stop, fields: map[*types.Var]bool{}}
	pkg, name, _ := strings.Cut(stop.Transition, ".")
	if pkg != r.c.pass.Pkg.Name() {
		return plan, "its Transition " + stop.Transition + " is no type of package " + r.c.pass.Pkg.Name()
	}
	object, _ := r.c.pass.Pkg.Scope().Lookup(name).(*types.TypeName)
	if object == nil {
		return plan, "its Transition " + stop.Transition + " is no type of package " + r.c.pass.Pkg.Name()
	}
	plan.named, _ = object.Type().(*types.Named)
	structure, _ := object.Type().Underlying().(*types.Struct)
	if plan.named == nil || structure == nil {
		return plan, "its Transition " + stop.Transition + " is no struct type"
	}
	for each := range structure.Fields() {
		if _, ok := each.Type().Underlying().(*types.Signature); ok {
			plan.fields[each] = true
		}
	}
	if len(plan.fields) == 0 {
		return plan, "its Transition " + stop.Transition + " has no func field"
	}
	return plan, ""
}

func (plan transition) holds(t types.Type) bool {
	return t != nil && types.Identical(t, plan.named)
}

func (r *run) executorParams(n *node, plan transition) []int {
	signature := r.signatureOf(n)
	if signature == nil {
		return nil
	}
	var indexes []int
	for index := range signature.Params().Len() {
		if plan.holds(signature.Params().At(index).Type()) {
			indexes = append(indexes, index)
		}
	}
	return indexes
}

func argumentAt(info *types.Info, call *ast.CallExpr, index int) ast.Expr {
	if selector, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok {
		if selection := info.Selections[selector]; selection != nil && selection.Kind() == types.MethodExpr {
			index++
		}
	}
	if index < len(call.Args) {
		return call.Args[index]
	}
	return nil
}

func (r *run) handedBy(n *node, plan transition, into *built) {
	if !n.api || n.body == nil {
		return
	}
	info := r.c.pass.TypesInfo
	ast.Inspect(n.body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.CallExpr:
			fn := calledIn(info, x)
			if fn == nil {
				return true
			}
			callee := r.c.byObject[fn.Origin()]
			if callee == nil {
				return true
			}
			for _, index := range r.executorParams(callee, plan) {
				if argument := argumentAt(info, x, index); argument != nil {
					r.handedTransition(n, argument, plan, into)
				}
			}
		}
		return true
	})
}

func (r *run) handedTransition(caller *node, argument ast.Expr, plan transition, into *built) {
	info := r.c.pass.TypesInfo
	switch x := ast.Unparen(argument).(type) {
	case *ast.CompositeLit:
		if plan.holds(info.TypeOf(x)) {
			r.storedIn(caller, x, plan, into)
			into.builders[caller] = true
			return
		}
	case *ast.CallExpr:
		if fn := calledIn(info, x); fn != nil {
			if returner := r.c.byObject[fn.Origin()]; returner != nil && r.returnsLiterals(returner, plan, 0, into) {
				into.returners[returner] = true
				into.builders[caller] = true
				return
			}
		}
	case *ast.Ident:
		variable, _ := info.Uses[x].(*types.Var)
		if variable != nil && caller.body.Pos() <= variable.Pos() && variable.Pos() < caller.body.End() {
			r.ownVariable(caller, variable, plan, into)
			return
		}
	}
	site, _ := report.SiteOf(r.c.pass, argument.Pos())
	into.faults = append(into.faults, fmt.Sprintf("%s hands an executor %s (%s:%d), a %s it does not build: it is not a literal, nor a variable "+
		"of its own that holds one it builds", caller.function(), types.ExprString(argument), site.Path, site.Line, plan.named.Obj().Name()))
}

func (r *run) ownVariable(caller *node, variable *types.Var, plan transition, into *built) {
	info := r.c.pass.TypesInfo
	if _, held := into.variables[variable]; held {
		return
	}
	into.variables[variable] = caller
	into.builders[caller] = true
	fault := func(at ast.Node, what string) {
		site, _ := report.SiteOf(r.c.pass, at.Pos())
		into.faults = append(into.faults, fmt.Sprintf("%s %s %s (%s:%d), the %s it hands an executor", caller.function(), what, variable.Name(), site.Path,
			site.Line, plan.named.Obj().Name()))
	}
	built := false
	assigned := func(target ast.Expr, value ast.Expr, result int) {
		switch x := ast.Unparen(value).(type) {
		case *ast.CompositeLit:
			if result < 0 && plan.holds(info.TypeOf(x)) {
				r.storedIn(caller, x, plan, into)
				built = true
				return
			}
		case *ast.CallExpr:
			if fn := calledIn(info, x); fn != nil {
				if returner := r.c.byObject[fn.Origin()]; returner != nil && r.returnsLiterals(returner, plan, max(result, 0), into) {
					into.returners[returner] = true
					built = true
					return
				}
			}
		}
		fault(target, "assigns, other than as a literal or a literal a function it calls returns,")
	}
	ast.Inspect(caller.body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.AssignStmt:
			for index, target := range x.Lhs {
				if selector, ok := ast.Unparen(target).(*ast.SelectorExpr); ok && len(x.Rhs) == len(x.Lhs) {
					holder, _ := ast.Unparen(selector.X).(*ast.Ident)
					if selection := info.Selections[selector]; holder != nil && info.Uses[holder] == variable && selection != nil &&
						plan.fields[asVar(selection.Obj())] {
						r.storedValue(caller, x.Rhs[index], into)
					}
					continue
				}
				ident, ok := ast.Unparen(target).(*ast.Ident)
				if !ok || info.ObjectOf(ident) != variable {
					continue
				}
				switch {
				case len(x.Rhs) == len(x.Lhs):
					assigned(target, x.Rhs[index], -1)
				case len(x.Rhs) == 1:
					assigned(target, x.Rhs[0], index)
				}
			}
		case *ast.ValueSpec:
			for index, name := range x.Names {
				if info.Defs[name] != variable {
					continue
				}
				switch {
				case len(x.Values) == len(x.Names):
					assigned(name, x.Values[index], -1)
				case len(x.Values) == 1:
					assigned(name, x.Values[0], index)
				case len(x.Values) == 0:
					built = true
				}
			}
		case *ast.UnaryExpr:
			if ident, ok := ast.Unparen(x.X).(*ast.Ident); ok && x.Op == token.AND && info.Uses[ident] == variable {
				fault(x, "takes the address of")
			}
		}
		return true
	})
	if !built {
		into.faults = append(into.faults, fmt.Sprintf("%s hands an executor %s, which it does not build as a %s", caller.function(), variable.Name(),
			plan.named.Obj().Name()))
	}
}

func (r *run) returnsLiterals(fn *node, plan transition, result int, into *built) bool {
	if !fn.api || fn.body == nil {
		return false
	}
	info := r.c.pass.TypesInfo
	signature := r.signatureOf(fn)
	if signature == nil || result >= signature.Results().Len() || !plan.holds(signature.Results().At(result).Type()) {
		return false
	}
	literals := true
	returns := 0
	ast.Inspect(fn.body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			returns++
			if result >= len(x.Results) {
				literals = false
				return true
			}
			literal, ok := ast.Unparen(x.Results[result]).(*ast.CompositeLit)
			if !ok || !plan.holds(info.TypeOf(literal)) {
				literals = false
				return true
			}
			r.storedIn(fn, literal, plan, into)
		}
		return true
	})
	return literals && returns > 0
}

func (r *run) storedIn(in *node, literal *ast.CompositeLit, plan transition, into *built) {
	info := r.c.pass.TypesInfo
	structure := plan.named.Underlying().(*types.Struct)
	for index, element := range literal.Elts {
		field, value := (*types.Var)(nil), element
		if pair, ok := element.(*ast.KeyValueExpr); ok {
			if key, ok := pair.Key.(*ast.Ident); ok {
				field, _ = info.Uses[key].(*types.Var)
			}
			value = pair.Value
		} else if index < structure.NumFields() {
			field = structure.Field(index)
		}
		if field != nil && plan.fields[field] {
			r.storedValue(in, value, into)
		}
	}
}

func (r *run) storedValue(in *node, value ast.Expr, into *built) {
	info := r.c.pass.TypesInfo
	switch x := ast.Unparen(value).(type) {
	case *ast.FuncLit:
		if n := r.c.byLit[x]; n != nil {
			into.values[n] = true
			return
		}
	case *ast.Ident, *ast.SelectorExpr:
		if fn, ok := info.Uses[identOf(x)].(*types.Func); ok {
			if n := r.c.byObject[fn.Origin()]; n != nil {
				into.values[n] = true
				return
			}
		}
	}
	if _, nilValue := info.Types[value]; nilValue && info.Types[value].IsNil() {
		return
	}
	site, _ := report.SiteOf(r.c.pass, value.Pos())
	into.faults = append(into.faults, fmt.Sprintf("%s stores %s (%s:%d) in a func field of the transition it builds, a function the census cannot name",
		in.function(), types.ExprString(value), site.Path, site.Line))
}

func (r *run) bindingStopFaults(code *builtCode, handler *node, held bindingWalk, plan transition, tried map[*node]bool) []finding {
	info := r.c.pass.TypesInfo
	w, key := held.walk, plan.key
	own := newBuilt()
	executors := map[*types.Var]*node{}
	pins := map[string]string{}
	var faults []string
	for _, n := range slices.SortedFunc(maps.Keys(w.visited), func(x, y *node) int { return strings.Compare(x.name, y.name) }) {
		signature := r.signatureOf(n)
		for _, index := range r.executorParams(n, plan) {
			executors[asVar(signature.Params().At(index))] = n
			pins[n.name] = r.entryCode(code, n)
		}
	}
	for _, each := range w.edges {
		if !w.visited[each.callee] || len(r.executorParams(each.callee, plan)) == 0 {
			continue
		}
		if !each.caller.api || each.caller.body == nil || each.call.expr == nil || each.callee.object == nil ||
			calledIn(info, each.call.expr) == nil || calledIn(info, each.call.expr).Origin() != each.callee.object.Origin() {
			faults = append(faults, fmt.Sprintf("%s runs the executor %s other than by a call of it the census reads", each.caller.function(),
				each.callee.function()))
			continue
		}
		for _, index := range r.executorParams(each.callee, plan) {
			argument := argumentAt(info, each.call.expr, index)
			if argument == nil {
				continue
			}
			if ident, ok := ast.Unparen(argument).(*ast.Ident); ok && executors[asVar(info.Uses[ident])] == each.caller {
				continue
			}
			r.handedTransition(each.caller, argument, plan, own)
		}
	}
	builders := map[*node]bool{}
	for n := range own.builders {
		builders[n] = true
	}
	for n := range own.returners {
		builders[n] = true
	}
	faults = append(faults, own.faults...)
	for _, n := range slices.SortedFunc(maps.Keys(w.visited), func(x, y *node) int { return strings.Compare(x.name, y.name) }) {
		faults = append(faults, r.fieldUses(n, plan, own.variables, executors)...)
	}
	for n := range own.values {
		if held.left[n] == key {
			faults = append(faults, fmt.Sprintf("the transition the binding's branch hands its executor stores %s, which the stop leaves out", n.name))
		}
	}
	leaves := newBuilt()
	for _, n := range r.c.named[key.Leaves] {
		if w.visited[n] {
			faults = append(faults, fmt.Sprintf("the binding's write walk reaches %s itself, so it runs the transition the stop leaves out", n.function()))
		}
		r.handedBy(n, plan, leaves)
		builders[n] = true
	}
	for n := range leaves.returners {
		builders[n] = true
	}
	if !slices.ContainsFunc(slices.Collect(maps.Keys(held.left)), func(n *node) bool { return held.left[n] == key && tried[n] }) {
		faults = append(faults, "it leaves out nothing the binding's write walk reaches for")
	}
	for n := range builders {
		pins[n.name] = r.entryCode(code, n)
	}
	pins[handler.name+" "+shortKey(held.bound.key)] = spanCode(r.c.pass.Fset, handler.body, held.bound.own)
	var findings []finding
	for _, fault := range faults {
		findings = append(findings, r.c.findingAt(held.bound.judge, checkStop, bindingStopText(key)+fault+bindingStopAdvice))
	}
	for _, name := range slices.Sorted(maps.Keys(pins)) {
		pinned, ok := plan.stop.Code[name]
		switch {
		case pins[name] == "":
			findings = append(findings, r.c.findingAt(held.bound.judge, checkStop, bindingStopText(key)+"it cannot pin the code of "+name+
				", whose dependencies the census cannot pin: build its statements from constants, declarations nothing assigns and functions of the module"))
		case !ok:
			findings = append(findings, r.c.findingAt(held.bound.judge, checkStop, bindingStopText(key)+"it pins no code of "+name+
				", which its claim rests on, and that code now hashes to "+pins[name]+": read the reason again against that code, and pin its hash "+
				"in Code (Stops in internal/dispatch/api/capability_census*.go) where the reason holds for it, or take the entry out"))
		case pinned != pins[name]:
			findings = append(findings, r.c.findingAt(held.bound.judge, checkStop, bindingStopText(key)+"it pins the code of "+name+" as "+pinned+
				", and that code now hashes to "+pins[name]+": read the reason again against that code, and pin its hash in Code "+
				"(Stops in internal/dispatch/api/capability_census*.go) where the reason holds for it, or take the entry out"))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(plan.stop.Code)) {
		if _, ok := pins[name]; !ok {
			findings = append(findings, r.c.findingAt(held.bound.judge, checkStop, bindingStopText(key)+"it pins the code of "+name+
				", which its claim does not rest on: take the pin out"))
		}
	}
	return findings
}

func (r *run) fieldUses(n *node, plan transition, variables map[*types.Var]*node, executors map[*types.Var]*node) []string {
	if !n.api || n.body == nil {
		return nil
	}
	info := r.c.pass.TypesInfo
	var faults []string
	at := func(expr ast.Node) string {
		site, _ := report.SiteOf(r.c.pass, expr.Pos())
		return site.Path + ":" + strconv.Itoa(site.Line)
	}
	targets := map[ast.Expr]bool{}
	ast.Inspect(n.body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.AssignStmt:
			for _, target := range x.Lhs {
				targets[ast.Unparen(target)] = true
				if ident, ok := ast.Unparen(target).(*ast.Ident); ok && executors[asVar(info.ObjectOf(ident))] != nil {
					faults = append(faults, fmt.Sprintf("%s assigns its parameter %s (%s), which holds the transition it is handed", n.function(), ident.Name, at(x)))
				}
			}
		case *ast.UnaryExpr:
			if ident, ok := ast.Unparen(x.X).(*ast.Ident); ok && x.Op == token.AND && executors[asVar(info.Uses[ident])] != nil {
				faults = append(faults, fmt.Sprintf("%s takes the address of its parameter %s (%s), which holds the transition it is handed", n.function(),
					ident.Name, at(x)))
			}
		}
		return true
	})
	ast.Inspect(n.body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.SelectorExpr:
			selection := info.Selections[x]
			if selection == nil || selection.Kind() != types.FieldVal || !plan.fields[asVar(selection.Obj())] {
				return true
			}
			var holder *types.Var
			if ident, ok := ast.Unparen(x.X).(*ast.Ident); ok {
				holder = asVar(info.Uses[ident])
			}
			switch {
			case targets[x]:
				if variables[holder] == nil {
					faults = append(faults, fmt.Sprintf("%s writes the func field %s of %s (%s), a %s no branch's builder hands an executor as its own",
						n.function(), x.Sel.Name, types.ExprString(x.X), at(x), plan.named.Obj().Name()))
				}
			case variables[holder] == nil && executors[holder] == nil:
				faults = append(faults, fmt.Sprintf("%s reads the func field %s of %s (%s), which is neither the %s an executor is handed nor one a "+
					"builder hands an executor", n.function(), x.Sel.Name, types.ExprString(x.X), at(x), plan.named.Obj().Name()))
			}
		}
		return true
	})
	return faults
}

func asVar(object types.Object) *types.Var {
	variable, _ := object.(*types.Var)
	if variable == nil {
		return nil
	}
	return variable.Origin()
}

func spanCode(fset *token.FileSet, body *ast.BlockStmt, within span) string {
	var text bytes.Buffer
	ast.Inspect(body, func(visited ast.Node) bool {
		statement, ok := visited.(ast.Stmt)
		if !ok || visited.Pos() < within.from || visited.End() > within.to {
			return true
		}
		if err := printer.Fprint(&text, fset, statement); err != nil {
			return false
		}
		text.WriteByte('\n')
		return false
	})
	sum := sha256.Sum256(text.Bytes())
	return hex.EncodeToString(sum[:8])
}

func shortKey(key string) string {
	dispatch := report.ModulePath + "/internal/dispatch/"
	return strings.NewReplacer(dispatch+"api.", "", dispatch, "").Replace(key)
}

func bindingStopText(key BindingKey) string {
	return fmt.Sprintf("%s: the binding stop of %s that leaves out the transition %s builds (Census.BindingStops): ", key.Route, key.Judge, key.Leaves)
}

func compareBindingKeys(x, y BindingKey) int {
	return strings.Compare(x.Route+"\x00"+x.Judge+"\x00"+x.Leaves, y.Route+"\x00"+y.Judge+"\x00"+y.Leaves)
}
