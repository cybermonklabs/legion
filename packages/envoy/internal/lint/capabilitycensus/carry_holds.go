package capabilitycensus

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

type laterPair struct {
	first, second *call
}

func (r *run) laterPairs(function, later string) map[*node][]laterPair {
	pairs := map[*node][]laterPair{}
	for _, n := range r.c.all {
		if !n.api {
			continue
		}
		for _, first := range n.calls {
			if first.expr == nil || r.c.calledName(first.expr) != function {
				continue
			}
			var second *call
			for _, each := range n.calls {
				if each.expr != nil && each.expr.Pos() > first.expr.End() && (second == nil || each.expr.Pos() < second.expr.Pos()) &&
					r.c.calledName(each.expr) == later {
					second = each
				}
			}
			if second != nil {
				pairs[n] = append(pairs[n], laterPair{first, second})
			}
		}
	}
	return pairs
}

func (r *run) writeWalks() []*walk {
	var walks []*walk
	for _, route := range slices.Sorted(maps.Keys(r.walks)) {
		walks = append(walks, r.walks[route])
	}
	if r.layers != nil {
		walks = append(walks, r.layers)
	}
	return walks
}

func (r *run) writeHolds(function, later string) map[*node]bool {
	held := map[*node]bool{}
	pairs := r.laterPairs(function, later)
	if len(pairs) == 0 {
		return held
	}
	info := r.c.pass.TypesInfo
	for _, w := range r.writeWalks() {
		from := map[*node][]edge{}
		for _, each := range w.edges {
			from[each.caller] = append(from[each.caller], each)
		}
		for _, writer := range slices.SortedFunc(maps.Keys(pairs), func(x, y *node) int { return strings.Compare(x.name, y.name) }) {
			if !w.visited[writer] {
				continue
			}
			held[writer] = true
			for _, between := range pairs[writer] {
				reach := r.holdTypesOf(between.second.expr)
				seen := map[*node]bool{}
				var queue []*node
				add := func(n *node) {
					held[n] = true
					if !seen[n] {
						seen[n] = true
						queue = append(queue, n)
					}
				}
				for _, at := range r.ownCalls(writer) {
					if at != between.second.expr && at.Pos() > between.first.expr.End() && at.End() <= between.second.expr.End() && reach.hands(info, at) {
						for _, callee := range r.calleesAt(writer, at, from[writer]) {
							add(callee)
						}
					}
				}
				for len(queue) > 0 {
					n := queue[0]
					queue = queue[1:]
					if !n.api || n.body == nil {
						for _, each := range from[n] {
							add(each.callee)
						}
						for _, literal := range n.literals {
							if w.visited[literal] {
								add(literal)
							}
						}
						continue
					}
					for _, at := range r.ownCalls(n) {
						if reach.hands(info, at) {
							for _, callee := range r.calleesAt(n, at, from[n]) {
								add(callee)
							}
						}
					}
					for _, each := range from[n] {
						if each.call.expr == nil {
							add(each.callee)
						}
					}
					for _, literal := range n.literals {
						if w.visited[literal] && reach.captures(info, literal) {
							add(literal)
						}
					}
				}
			}
		}
	}
	return held
}

func (r *run) ownCalls(n *node) []*ast.CallExpr {
	var calls []*ast.CallExpr
	ast.Inspect(n.body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.CallExpr:
			calls = append(calls, x)
		}
		return true
	})
	return calls
}

func (r *run) calleesAt(n *node, at *ast.CallExpr, edges []edge) []*node {
	var callees []*node
	for _, each := range edges {
		if each.call.expr == at && !slices.Contains(callees, each.callee) {
			callees = append(callees, each.callee)
		}
	}
	if fn := r.c.calledFunc(at); fn != nil && fn.Pkg() != nil && report.InModule(fn.Pkg().Path()) {
		if callee := r.c.nodeOf(fn); callee != nil && !slices.Contains(callees, callee) {
			callees = append(callees, callee)
		}
	}
	return callees
}

type holdTypes struct {
	operands referents
	reached  map[string]bool
}

type referents struct {
	types   map[string]bool
	dynamic bool
}

func (held referents) empty() bool {
	return len(held.types) == 0 && !held.dynamic
}

func (r *run) holdTypesOf(later *ast.CallExpr) *holdTypes {
	info := r.c.pass.TypesInfo
	reach := &holdTypes{operands: referents{types: map[string]bool{}}, reached: map[string]bool{}}
	for _, operand := range operands(info, later) {
		held := referentsOf(info.TypeOf(operand))
		maps.Copy(reach.operands.types, held.types)
		reach.operands.dynamic = reach.operands.dynamic || held.dynamic
	}
	return reach
}

func referentsOf(t types.Type) referents {
	held := referents{types: map[string]bool{}}
	seen := map[string]bool{}
	var visit func(t types.Type)
	visit = func(t types.Type) {
		if t == nil {
			return
		}
		key := types.TypeString(t, nil)
		if seen[key] || noHold(t) {
			return
		}
		seen[key] = true
		switch u := t.Underlying().(type) {
		case *types.Pointer:
			held.types[types.TypeString(u.Elem(), nil)] = true
			visit(u.Elem())
		case *types.Slice:
			held.types[types.TypeString(u.Elem(), nil)] = true
			visit(u.Elem())
		case *types.Map:
			held.types[key] = true
			visit(u.Key())
			visit(u.Elem())
		case *types.Chan:
			held.types[key] = true
			visit(u.Elem())
		case *types.Signature, *types.Interface:
			held.dynamic = true
		case *types.Struct:
			for index := range u.NumFields() {
				visit(u.Field(index).Type())
			}
		case *types.Array:
			visit(u.Elem())
		case *types.Basic:
			held.dynamic = held.dynamic || u.Kind() == types.UnsafePointer
		}
	}
	visit(t)
	return held
}

func noHold(t types.Type) bool {
	if pointer, ok := t.(*types.Pointer); ok {
		t = pointer.Elem()
	}
	key := namedKey(t)
	return key == "context.Context" || slices.Contains(program.DatabaseReceivers, key)
}

func (reach *holdTypes) reaches(t types.Type) bool {
	if t == nil {
		return false
	}
	key := types.TypeString(t, nil)
	if reached, read := reach.reached[key]; read {
		return reached
	}
	held := referentsOf(t)
	reached := !held.empty() && !reach.operands.empty() &&
		(held.dynamic || reach.operands.dynamic || slices.ContainsFunc(slices.Collect(maps.Keys(held.types)), func(each string) bool { return reach.operands.types[each] }))
	reach.reached[key] = reached
	return reached
}

func (reach *holdTypes) hands(info *types.Info, call *ast.CallExpr) bool {
	return slices.ContainsFunc(operands(info, call), func(operand ast.Expr) bool { return reach.reaches(info.TypeOf(operand)) })
}

func (reach *holdTypes) captures(info *types.Info, literal *node) bool {
	captured := false
	ast.Inspect(literal.body, func(visited ast.Node) bool {
		if ident, ok := visited.(*ast.Ident); ok && !captured {
			if variable, ok := info.Uses[ident].(*types.Var); ok && !variable.IsField() && (variable.Pos() < literal.lit.Pos() || variable.Pos() > literal.lit.End()) {
				captured = reach.reaches(variable.Type())
			}
		}
		return !captured
	})
	return captured
}

type statementTables struct {
	name                  string
	at                    place
	text                  string
	writes, reads         []string
	unwritten, unreadable string
}

func (w *writesWalk) statementTables(statement writeStatement, at reading) []statementTables {
	const unreadSQL = "sends a statement whose SQL the census cannot read"
	switch statement.kind {
	case begins, commits, rollsBack, sendsBatch:
		return nil
	case copies:
		return []statementTables{{name: at.fn.name, at: at.at, unwritten: "sends a statement that copies rows into a table the census does not read"}}
	}
	texts := at.texts
	if at.known {
		texts = []string{at.text}
	}
	if len(texts) == 0 {
		return []statementTables{{name: at.fn.name, at: at.at, unwritten: unreadSQL, unreadable: unreadSQL}}
	}
	var tables []statementTables
	for _, text := range texts {
		text = uncommented(text)
		each := statementTables{name: at.fn.name, at: at.at, text: text}
		read, relations := w.readSQL(text), w.relations(text)
		switch {
		case read.unread != "":
			each.unwritten = "sends a statement " + read.unread
			each.unreadable = each.unwritten
		case len(read.unproven) > 0:
			each.unwritten = "sends a statement that calls " + strings.Join(read.unproven, ", ") + ", which the census cannot show writes nothing"
		case runtimeTable(at.fn, text):
			each.unwritten = "sends a statement that writes a table its code names at run time"
		case !relations.parsed && scannedWrite(text):
			each.unwritten = "sends a statement whose text Postgres's parser does not read"
		case relations.unnamed:
			each.unwritten = "sends a statement that writes a relation Postgres's parser names none of"
		default:
			each.writes = relations.writes
		}
		if each.unreadable == "" {
			each.reads, each.unreadable = w.readTables(read, relations)
		}
		tables = append(tables, each)
	}
	return tables
}

func (w *writesWalk) readTables(read sqlRead, relations sqlRelations) (reads []string, unreadable string) {
	for _, name := range read.calls {
		if _, builtin := readOnlyBuiltins[name]; !builtin {
			return nil, "sends a statement that calls " + name + ", which can read tables its text does not name"
		}
	}
	if !relations.parsed {
		return nil, "sends a statement whose text Postgres's parser does not read"
	}
	for _, name := range relations.reads {
		if _, view := w.table.Views[name]; view {
			return nil, "sends a statement that reads the view " + name + ", whose tables its text does not name"
		}
	}
	return relations.reads, ""
}

func (r *run) laterAtCall(key SiteKey) string {
	if why, read := r.carry.atCall[key]; read {
		return why
	}
	why := ""
	later := r.carry.translations[key].Later
	reads := r.tablesOf(nil, 0, 0, r.c.named[later]...)
	if len(reads) > 0 {
		pairs := r.laterPairs(key.Function, later)
		walks := r.writeWalks()
		var found []string
		for _, writer := range slices.SortedFunc(maps.Keys(pairs), func(x, y *node) int { return strings.Compare(x.name, y.name) }) {
			if !slices.ContainsFunc(walks, func(w *walk) bool { return w.visited[writer] }) {
				continue
			}
			for _, between := range pairs[writer] {
				found = append(found, r.tablesMeet(r.tablesOf(writer, between.first.expr.End(), between.second.expr.Pos(), writer), reads)...)
			}
		}
		slices.Sort(found)
		why = strings.Join(slices.Compact(found), "; ")
	}
	r.carry.atCall[key] = why
	return why
}

func (r *run) tablesOf(windowed *node, from, to token.Pos, nodes ...*node) []statementTables {
	w := r.c.newWritesWalk(r, r.carry.table, tablesWalk)
	w.windowed, w.from, w.to, w.scanned = windowed, from, to, r.carry.scanned
	for _, n := range nodes {
		w.visit(n)
	}
	w.settleRowReads()
	var tables []statementTables
	for _, statement := range w.statements {
		for _, at := range w.readings(statement) {
			tables = append(tables, w.statementTables(statement, at)...)
		}
	}
	for _, found := range w.findings {
		what := "is where the walk of the writes reports that " + found.fault
		tables = append(tables, statementTables{name: found.subject, at: place{at: found.at, site: found.site}, unwritten: what, unreadable: what})
	}
	return tables
}

func (r *run) where(statement statementTables) string {
	if statement.at.at.IsValid() {
		return statement.name + " at " + r.c.place(statement.at.at)
	}
	return statement.name + " at " + statement.at.site.Path + ":" + strconv.Itoa(statement.at.site.Line)
}

func (r *run) tablesMeet(between, reads []statementTables) []string {
	var unreadable *statementTables
	readers := map[string]statementTables{}
	for _, each := range reads {
		if each.unreadable != "" && unreadable == nil {
			unreadable = &each
		}
		for _, relation := range each.reads {
			if _, met := readers[relation]; !met {
				readers[relation] = each
			}
		}
	}
	var found []string
	reading := r.where(reads[0]) + " reads " + strings.Join(reads[0].reads, ", ")
	if unreadable != nil {
		reading = r.where(*unreadable) + " " + unreadable.unreadable
	}
	for _, each := range between {
		if each.unwritten != "" {
			found = append(found, fmt.Sprintf("%s %s, and %s", r.where(each), each.unwritten, reading))
			continue
		}
		for _, table := range each.writes {
			if reader, met := readers[table]; met {
				found = append(found, fmt.Sprintf("%s writes %s, which %s reads", r.where(each), table, r.where(reader)))
			} else if unreadable != nil {
				found = append(found, fmt.Sprintf("%s writes %s, and %s %s", r.where(each), table, r.where(*unreadable), unreadable.unreadable))
			}
		}
	}
	return found
}

func (r *run) answersAtCall(n *node, later string) bool {
	if !n.api || n.body == nil {
		return false
	}
	reached := map[*node]bool{}
	queue := slices.Clone(r.c.named[later])
	for len(queue) > 0 {
		each := queue[0]
		queue = queue[1:]
		if reached[each] {
			continue
		}
		reached[each] = true
		for _, c := range each.calls {
			queue = append(queue, c.callees...)
		}
	}
	answers := false
	ast.Inspect(n.body, func(visited ast.Node) bool {
		if call, ok := visited.(*ast.CallExpr); ok && !answers {
			answers = slices.ContainsFunc(r.c.atCallRules[call], func(rule *node) bool { return reached[rule] })
		}
		return !answers
	})
	return answers
}
