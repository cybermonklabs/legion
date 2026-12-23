package capabilitycensus

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// What a write runs between its call of a translation's function and the later call it leaves
// the dropped error to (Translation.Later): the functions it hands a value the later call's
// operands can share memory with, which Translation.Holds pins (writeHolds), and the tables its
// statements write, which decide whether a judge may hold the later call's answer or must answer
// it at call time (laterAtCall).

// laterPair is a call of a translation's function (first) and the first call of its later function
// after it (second), both made by one function of package api.
type laterPair struct {
	first, second *call
}

// laterPairs is each function of package api that makes a call of function and after it a call of
// later, with each such pair.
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

// writeWalks is each write walk of the run: each route's, by its route, and routeLayers'.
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

// writeHolds is, on each write walk of the run, each function of package api the walk runs that
// makes a call of function and after it a call of later (laterPairs), and each function it runs
// from the calls it makes between the two, later's arguments included, that is handed a value that
// can share memory with later's operands there (holdTypes). A function of package api so handed is
// followed into each call of its own body that hands such a value, its receiver included, and into
// each function literal of its own that names one. A call of package api's runs what the walk ran
// at it and, read from the syntax, the function it names, which the program's summary keeps only
// where it holds an effect a rule reads, though it can write through what it is handed. The
// summary does not keep what a call of another package's body hands, so a function of another
// package so handed is followed into each function the walk reaches from it, as far as the walk
// goes, a function it stops at included.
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

// ownCalls is each call of n's own body, a function of package api's, outside its function
// literals.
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

// calleesAt is each function at, a call of n's, runs: each the walk ran there (edges, the walk's
// edges from n), and the function or method it names.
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

// holdTypes is what a later call's operands can share memory with: the referents of their types
// (referentsOf), each read type's answer kept.
type holdTypes struct {
	operands referents
	reached  map[string]bool
}

// referents is what a value of a type can hold a reference to, through which a function handed it
// can write: the type a pointer or a slice of it points into, and a map or a channel of it, each by
// its type's text; dynamic marks a func value or an interface, which can hold a reference to any
// type (a closure's captured variables, an interface's dynamic value).
type referents struct {
	types   map[string]bool
	dynamic bool
}

// empty reports whether a value of the type holds no reference at all.
func (held referents) empty() bool {
	return len(held.types) == 0 && !held.dynamic
}

// holdTypesOf is the holdTypes of later, a call of a translation's later function.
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

// referentsOf is the referents of t, read through its fields, its elements and its named types'
// underlying types. Strings, numbers and booleans hold none, and nor do a context.Context, whose
// values context.WithValue holds, and a database handle (program.DatabaseReceivers), whose
// writes reach the database, which laterAtCall reads instead.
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

// noHold reports whether t, or what it points to, is a context.Context or a database handle.
func noHold(t types.Type) bool {
	if pointer, ok := t.(*types.Pointer); ok {
		t = pointer.Elem()
	}
	key := namedKey(t)
	return key == "context.Context" || slices.Contains(program.DatabaseReceivers, key)
}

// reaches reports whether a value of t can share memory with the later call's operands: both hold
// a reference, one of them through a func value or an interface, or both a reference into one
// type.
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

// hands reports whether call hands its callee a value that reaches the later call's operands: its
// receiver, where it calls a method of a value, or an argument.
func (reach *holdTypes) hands(info *types.Info, call *ast.CallExpr) bool {
	return slices.ContainsFunc(operands(info, call), func(operand ast.Expr) bool { return reach.reaches(info.TypeOf(operand)) })
}

// captures reports whether literal names a variable declared outside it whose type reaches the
// later call's operands.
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

// statementTables is what a walk of the tables (tablesOf) reads of one statement, or of one place
// the walk of the capability route's writes would report: the function that sends it and where,
// the relations it writes and each writing SQL function it calls, the relations it reads
// (sqlRelations), and, said after where it is, why the census cannot read what it writes
// (unwritten) or what it reads (unreadable), "" where it can.
type statementTables struct {
	name                  string
	at                    place
	writes, reads         []string
	unwritten, unreadable string
}

// statementTables is what a walk of the tables reads of at, one reading of statement. A begin, a
// commit, a rollback and a batch's send read and write no table: a batch's statements are read
// at each of its Queues. A statement whose text Postgres's parser does not read, and in which the
// scanner reads a write's keyword (scannedWrite), writes what the census cannot read.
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
		each := statementTables{name: at.fn.name, at: at.at}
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

// readTables is each relation a statement's SQL, which the scanner read as read and the parser as
// relations, reads; unreadable says why the census cannot read them all: the parser does not read
// the text, it reads a view (Census.Views names each view the migrations leave), which reads
// tables its text does not name, or it calls a function other than a built-in readOnlyBuiltins
// names, which can read any table.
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

// laterAtCall is why the judges must answer the later call of the translation at key at call time
// rather than hold its answer: a write that makes a call of the entry's function and then one of
// its later function (laterPairs) sends between the two, on any walk of its body and its callees
// (tablesOf, which enters every stop), a statement that writes a relation a statement the later
// function sends reads, or makes a call or sends a statement whose writes the census cannot read
// while the later function sends a statement or makes such a call, or any write while the census
// cannot read the relations the later function reads. It names each such statement or call, sorted
// and joined by "; "; "" where no write sends one. It is read once for each entry.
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

// tablesOf is what a walk of the tables from nodes reads of each statement it reaches, and of each
// place it reaches that the walk of the capability route's writes would report, which the census
// reads as a statement whose writes and reads it cannot read; it walks only the calls and literals
// of windowed's own body that lie between from and to.
func (r *run) tablesOf(windowed *node, from, to token.Pos, nodes ...*node) []statementTables {
	w := r.c.newWritesWalk(r, r.carry.table, tablesWalk)
	w.windowed, w.from, w.to, w.scanned = windowed, from, to, r.carry.scanned
	for _, n := range nodes {
		w.visit(n)
	}
	w.settleRowReads()
	if len(nodes) > 0 && strings.Contains(nodes[0].name, "patchLabelsMergeRefusal") {
		for _, statement := range w.statements {
			if !strings.Contains(statement.fn.name, "TraceRelease") {
				continue
			}
			seen := map[*node]bool{}
			for n := statement.fn; n != nil && !seen[n]; {
				seen[n] = true
				sites := w.sites[n]
				if len(sites) == 0 {
					fmt.Fprintf(os.Stderr, "DEBUGPATH root %s\n", n.name)
					break
				}
				s := sites[0]
				where := ""
				if s.at.at.IsValid() {
					where = r.c.place(s.at.at)
				} else {
					where = s.at.site.Path + ":" + strconv.Itoa(s.at.site.Line)
				}
				fmt.Fprintf(os.Stderr, "DEBUGPATH %s <- %s at %s passed=%v byValue=%v (%d sites)\n", n.name, s.caller.name, where, s.passed, s.byValue, len(sites))
				n = s.caller
			}
			break
		}
	}
	var tables []statementTables
	for _, statement := range w.statements {
		for _, at := range w.readings(statement) {
			tables = append(tables, w.statementTables(statement, at)...)
		}
	}
	for _, found := range w.findings {
		what, _, _ := strings.Cut(found.message, ": ")
		what = "is where the walk of the writes reports that " + what
		tables = append(tables, statementTables{name: found.subject, at: place{at: found.at, site: found.site}, unwritten: what, unreadable: what})
	}
	return tables
}

// tablesMeet is, for each statement of between that writes what a statement of reads, the later
// function's, reads, or that the census cannot read, why the judges answer the later call at call
// time; between's statements are those a write sends between its two calls, and reads is never
// empty.
func (r *run) tablesMeet(between, reads []statementTables) []string {
	where := func(statement statementTables) string {
		if statement.at.at.IsValid() {
			return statement.name + " at " + r.c.place(statement.at.at)
		}
		return statement.name + " at " + statement.at.site.Path + ":" + strconv.Itoa(statement.at.site.Line)
	}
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
	reading := where(reads[0]) + " reads " + strings.Join(reads[0].reads, ", ")
	if unreadable != nil {
		reading = where(*unreadable) + " " + unreadable.unreadable
	}
	for _, each := range between {
		if each.unwritten != "" {
			found = append(found, fmt.Sprintf("%s %s, and %s", where(each), each.unwritten, reading))
			continue
		}
		for _, table := range each.writes {
			if reader, met := readers[table]; met {
				found = append(found, fmt.Sprintf("%s writes %s, which %s reads", where(each), table, where(reader)))
			} else if unreadable != nil {
				found = append(found, fmt.Sprintf("%s writes %s, and %s %s", where(each), table, where(*unreadable), unreadable.unreadable))
			}
		}
	}
	return found
}

// answersAtCall reports whether n, a function of package api, makes in its own body a
// ruleAtCallOf call whose entry of Census.AtCalls names later, or a function later's calls run,
// at any depth: the rule whose own body makes later's refusal.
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
