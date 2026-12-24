package capabilitycensus

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	pg_query "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/sjawhar/envoy/internal/lint/internal/routes"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
	"github.com/sjawhar/envoy/internal/lint/keyedwrite"
)

// ControllerBinding is what the site stop of recheckAdmittedController's OAUTH_SCOPE_REQUIRED
// leans on, that no route the controller rule admits writes the project/session binding the
// recheck reads (project_controllers). Writers are the functions, by the census's name, whose
// statements may write it. Cascades are the foreign keys of the migrations through which a write
// of another table writes it, Functions the functions of the migrations whose body writes it, and
// Tables the tables of the migrations whose trigger or rule writes it; a test holds each to the
// migrations. Unread are the statements whose SQL the census cannot read that cannot write it,
// by site, each with why and the code it pins.
type ControllerBinding struct {
	Writers   []string
	Cascades  []BindingCascade
	Functions []string
	Tables    []string
	Unread    map[SiteKey]BindingRead
}

// BindingCascade is a foreign key of project_controllers, or of a table one cascades into, whose
// action writes project_controllers: where Delete, a delete or a truncate of Table, and an
// update of any of Columns of Table.
type BindingCascade struct {
	Table   string
	Delete  bool
	Columns []string
}

// BindingRead is a statement whose SQL the census cannot read (ControllerBinding.Unread): why it
// cannot write project_controllers, and the hash of the code that builds its text.
type BindingRead struct {
	Code, Reason string
}

var controllerBinding = ControllerBinding{
	Writers:  []string{"api.server.storeProjectController"},
	Cascades: []BindingCascade{{Table: "projects", Delete: true}},
}

const (
	controllerRuleName       = "controllerRule"
	controllerTable          = "project_controllers"
	controllerStop           = "the function literal #1 in api.recheckAdmittedController"
	controllerStopCode       = "OAUTH_SCOPE_REQUIRED"
	controllerBindingSubject = "controller-binding"
	bindingEntryAdvice       = "send its SQL as a constant, build it from constant pieces alone, or name it in Census.ControllerBinding.Unread with why it " +
		"cannot write " + controllerTable + ", pinning the code that builds it"
)

func (r *run) controllerBindingFaults() []finding {
	if _, held := r.stops.site[controllerStop][controllerStopCode]; !held {
		return nil
	}
	binding := r.carry.table.ControllerBinding
	aside := r.aside()
	writers, faults := aside.bindingWriters(binding)
	faults = append(faults, aside.bindingValues(writers)...)
	return append(faults, aside.bindingRoutes(writers)...)
}

func (r *run) aside() *run {
	unread := *r.unread
	unread.shapes, unread.findings, unread.met, unread.unresolved = map[*call]*shape{}, map[finding]bool{}, map[string]bool{}, nil
	aside := *r
	aside.stops, aside.startupTypes, aside.unread = stops{}, nil, &unread
	return &aside
}

func (r *run) bindingFault(n *node, at place, message string) finding {
	found := r.c.findingAt(n, checkStop, message)
	found.subject = controllerBindingSubject
	if at.at.IsValid() || at.site.Path != "" {
		found.at, found.site = at.at, at.site
	}
	return found
}

func (r *run) placeOf(at place) string {
	if at.at.IsValid() {
		return r.c.place(at.at)
	}
	return at.site.Path + ":" + strconv.Itoa(at.site.Line)
}

type bindingUnread struct {
	fn     *node
	at     place
	why    string
	hash   string
	others map[*node]string
}

func (r *run) bindingWriters(binding ControllerBinding) (map[*node][]string, []finding) {
	w := r.c.newWritesWalk(r, r.carry.table, tablesWalk)
	w.scanned = r.carry.scanned
	for _, n := range r.c.all {
		if r.c.inProduction(n) {
			w.visit(n)
		}
	}
	w.settleRowReads()
	writers := map[*node][]string{}
	unread := map[SiteKey]bindingUnread{}
	for _, statement := range w.statements {
		if !r.c.inProduction(statement.fn) {
			continue
		}
		for _, at := range w.readings(statement) {
			writes, why, hash := w.bindingRead(binding, statement, at)
			switch {
			case writes != "":
				writers[at.fn] = append(writers[at.fn], "at "+r.placeOf(at.at)+" "+writes)
			case why != "":
				each, held := unread[statement.key]
				if !held {
					each = bindingUnread{fn: at.fn, at: at.at, why: why, hash: hash, others: map[*node]string{}}
				}
				each.others[at.fn] = "at " + r.placeOf(at.at) + " " + why
				unread[statement.key] = each
			}
		}
	}
	var faults []finding
	met := map[string]bool{}
	for _, n := range slices.SortedFunc(maps.Keys(writers), func(x, y *node) int { return strings.Compare(x.name, y.name) }) {
		listed := slices.Contains(binding.Writers, n.function())
		met[n.function()] = met[n.function()] || listed
		if !listed {
			faults = append(faults, r.bindingFault(n, place{}, n.function()+" "+strings.Join(writers[n], "; ")+
				", and Census.ControllerBinding.Writers does not name it: recheckAdmittedController's site stop holds only while every function that can write "+
				controllerTable+" is listed there and no route the controller rule admits reaches one; send the write from a listed writer, or list it"))
		}
	}
	for _, name := range binding.Writers {
		if !met[name] {
			faults = append(faults, r.c.staleAt(name, checkStop, "Census.ControllerBinding.Writers names "+name+", which sends no statement that writes "+controllerTable+
				": take it off"))
		}
	}
	reach := maps.Clone(writers)
	for _, key := range slices.SortedFunc(maps.Keys(unread), compareSites) {
		each := unread[key]
		entry, named := binding.Unread[key]
		fault := ""
		switch {
		case !named:
			advice := bindingEntryAdvice
			if each.hash != "" {
				advice += ", which hashes to " + each.hash
			}
			fault = each.fn.function() + " " + each.why + ", so the census cannot tell whether it writes " + controllerTable +
				", the binding recheckAdmittedController reads again before a controller-admitted write commits: " + advice
		case each.hash == "":
			fault = each.fn.function() + " " + each.why + ", and the census holds no text of the code that builds it, so its entry of " +
				"Census.ControllerBinding.Unread cannot pin it: send its SQL as a constant"
		case entry.Code != each.hash:
			fault = "Census.ControllerBinding.Unread pins the code that builds this statement as " + entry.Code + ", and that code now hashes to " + each.hash +
				": read the statement again and pin its hash where the entry's reason holds for it, or take the entry off"
		}
		if fault != "" {
			faults = append(faults, r.bindingFault(each.fn, each.at, fault))
			for fn, why := range each.others {
				reach[fn] = append(reach[fn], why)
			}
		}
	}
	for _, key := range slices.SortedFunc(maps.Keys(binding.Unread), compareSites) {
		if _, met := unread[key]; !met {
			faults = append(faults, r.c.staleAt(key.Function, checkStop, "Census.ControllerBinding.Unread names its "+key.Form+" "+strconv.Itoa(key.Ordinal)+
				", which is no statement of the production code whose SQL the census cannot read: take the entry off, or point it at the statement it names"))
		}
	}
	for fn, reasons := range reach {
		slices.Sort(reasons)
		reach[fn] = slices.Compact(reasons)
	}
	return reach, faults
}

func (w *writesWalk) bindingRead(binding ControllerBinding, statement writeStatement, at reading) (writes, why, hash string) {
	switch statement.kind {
	case begins, commits, rollsBack, sendsBatch:
		return "", "", ""
	case copies:
		return "", "sends a statement that copies rows into a table its SQL does not name", ""
	}
	texts := at.texts
	if at.known {
		texts = []string{at.text}
	}
	if len(texts) == 0 {
		return w.bindingBuilt(binding, statement, at)
	}
	for _, text := range texts {
		text = uncommented(text)
		read, relations := w.readSQL(text), w.relations(text)
		switch {
		case read.unread != "":
			return "", "sends a statement " + read.unread, ""
		case !relations.parsed:
			return "", "sends a statement whose text Postgres's parser does not read", ""
		case relations.unnamed:
			return "", "sends a statement that writes a relation Postgres's parser names none of", ""
		case runtimeTable(at.fn, text):
			return "", "sends a statement that writes a table its code names at run time", ""
		}
		if writes := binding.writes(text, relations.writes, read.calls); writes != "" {
			return "sends a statement that " + writes, "", ""
		}
		if unlisted := binding.unlisted(read.unproven); len(unlisted) > 0 {
			return "", "sends a statement that calls " + strings.Join(unlisted, ", ") + ", which is neither a built-in the census lists as reading only nor a " +
				"function of the migrations", ""
		}
	}
	return "", "", ""
}

func (w *writesWalk) bindingBuilt(binding ControllerBinding, statement writeStatement, at reading) (writes, why, hash string) {
	const unread = "sends a statement whose SQL the census cannot read"
	built := w.builder(statement, nil)
	if !built.read {
		return "", unread, ""
	}
	for _, fn := range []*node{statement.fn, at.fn} {
		if fn.fn != nil && len(fn.fn.Function.RuntimeWrites) > 0 {
			return "", unread + ", in a function that writes a table its code names at run time", built.hash
		}
	}
	pieces := slices.Concat(built.pieces, w.c.code.builtJoins(built.in, built.text))
	for _, name := range binding.named() {
		pattern := regexp.MustCompile(sqltext.TablePattern(name))
		if slices.ContainsFunc(pieces, pattern.MatchString) {
			return unread + ", built from pieces that name " + name, "", ""
		}
	}
	if len(built.others) > 0 {
		return "", unread + ", built from " + strings.Join(built.others, "; ") + ", which no constant holds", built.hash
	}
	if unlisted := binding.unlisted(w.unprovenPieces(pieces)); len(unlisted) > 0 {
		return "", unread + ", built from pieces that call " + strings.Join(unlisted, ", ") + ", which is neither a built-in the census lists as reading only nor a " +
			"function of the migrations", built.hash
	}
	return "", "", ""
}

func (binding ControllerBinding) named() []string {
	names := []string{controllerTable}
	for _, cascade := range binding.Cascades {
		names = append(names, cascade.Table)
	}
	return slices.Concat(names, binding.Tables, binding.Functions)
}

func (binding ControllerBinding) unlisted(unproven []string) []string {
	return slices.DeleteFunc(slices.Clone(unproven), func(name string) bool {
		return lockingFunction(name) || slices.Contains(keyedwrite.WritingSQLFunctions, name)
	})
}

func (binding ControllerBinding) writes(text string, writes, calls []string) string {
	for _, table := range writes {
		switch {
		case table == controllerTable:
			return "writes " + controllerTable
		case slices.Contains(binding.Tables, table):
			return "writes " + table + ", whose trigger or rule writes " + controllerTable
		}
	}
	for _, cascade := range binding.Cascades {
		if slices.Contains(writes, cascade.Table) && cascades(text, cascade) {
			return "writes " + cascade.Table + ", whose foreign key action writes " + controllerTable
		}
	}
	for _, name := range calls {
		if slices.Contains(binding.Functions, name) {
			return "calls " + name + ", whose body writes " + controllerTable
		}
	}
	return ""
}

func cascades(text string, cascade BindingCascade) bool {
	tree, err := pgquery.Parse(text)
	if err != nil {
		return true
	}
	updates := func(targets []*pg_query.Node) bool {
		return slices.ContainsFunc(targets, func(target *pg_query.Node) bool {
			return slices.Contains(cascade.Columns, target.GetResTarget().GetName())
		})
	}
	found := false
	var visit func(message protoreflect.Message)
	visit = func(message protoreflect.Message) {
		switch x := message.Interface().(type) {
		case *pg_query.DeleteStmt:
			found = found || cascade.Delete && relationName(x.GetRelation()) == cascade.Table
		case *pg_query.TruncateStmt:
			for _, relation := range x.GetRelations() {
				found = found || cascade.Delete && relationName(relation.GetRangeVar()) == cascade.Table
			}
		case *pg_query.UpdateStmt:
			found = found || relationName(x.GetRelation()) == cascade.Table && updates(x.GetTargetList())
		case *pg_query.InsertStmt:
			found = found || relationName(x.GetRelation()) == cascade.Table && updates(x.GetOnConflictClause().GetTargetList())
		case *pg_query.MergeStmt:
			for _, each := range x.GetMergeWhenClauses() {
				clause := each.GetMergeWhenClause()
				found = found || relationName(x.GetRelation()) == cascade.Table &&
					(cascade.Delete && clause.GetCommandType() == pg_query.CmdType_CMD_DELETE || updates(clause.GetTargetList()))
			}
		}
		message.Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
			switch {
			case field.IsList() && field.Message() != nil:
				for index := range value.List().Len() {
					visit(value.List().Get(index).Message())
				}
			case !field.IsMap() && field.Message() != nil:
				visit(value.Message())
			}
			return true
		})
	}
	visit(tree.ProtoReflect())
	return found
}

func (r *run) bindingMembers(writers map[*node][]string) map[*node]*node {
	var origins []*node
	for _, n := range r.c.all {
		if r.c.inProduction(n) {
			origins = append(origins, n)
		}
	}
	callers := map[*node][]*node{}
	for _, each := range r.walkFrom("", origins...).edges {
		callers[each.callee] = append(callers[each.callee], each.caller)
	}
	for _, n := range r.c.all {
		for _, literal := range n.literals {
			callers[literal] = append(callers[literal], n)
		}
	}
	reaches := map[*node]*node{}
	var queue []*node
	for _, n := range slices.SortedFunc(maps.Keys(writers), func(x, y *node) int { return strings.Compare(x.name, y.name) }) {
		reaches[n] = n
		queue = append(queue, n)
	}
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		for _, caller := range callers[n] {
			if _, held := reaches[caller]; !held && r.c.inProduction(caller) {
				reaches[caller] = reaches[n]
				queue = append(queue, caller)
			}
		}
	}
	return reaches
}

func (r *run) bindingValues(writers map[*node][]string) []finding {
	if len(writers) == 0 {
		return nil
	}
	members := r.bindingMembers(writers)
	var faults []finding
	fault := func(n *node, at place, how string) {
		writes := "reaches " + members[n].function() + ", which writes " + controllerTable
		if members[n] == n {
			writes = "writes " + controllerTable
		}
		faults = append(faults, r.bindingFault(n, at, n.name+" "+writes+", and "+how+", where the census cannot hold every call through it to a route the "+
			"controller rule admits: call it by name, or keep the write off it"))
	}
	info := r.c.pass.TypesInfo
	handlers := map[*ast.Ident]bool{}
	for _, each := range r.c.read.Declared {
		if handler := namingIdent(each.Fields[routes.FieldHandler]); handler != nil {
			handlers[handler] = true
		}
	}
	member := func(expression ast.Expr) *node {
		fn, _ := info.Uses[namingIdent(expression)].(*types.Func)
		if fn == nil {
			return nil
		}
		n := r.c.nodeOf(fn)
		if _, held := members[n]; !held {
			return nil
		}
		return n
	}
	for _, file := range r.c.files {
		called := map[*ast.Ident]bool{}
		invoked := map[*ast.FuncLit]bool{}
		ast.Inspect(file, func(visited ast.Node) bool {
			switch x := visited.(type) {
			case *ast.GoStmt:
				if n := member(x.Call.Fun); n != nil {
					fault(n, place{at: x.Pos()}, "a go statement runs it")
				}
				if literal, ok := ast.Unparen(x.Call.Fun).(*ast.FuncLit); ok {
					if n := r.c.byLit[literal]; n != nil {
						if _, held := members[n]; held {
							fault(n, place{at: x.Pos()}, "a go statement runs it")
						}
					}
				}
			case *ast.CallExpr:
				fun := ast.Unparen(x.Fun)
				switch generic := fun.(type) {
				case *ast.IndexExpr:
					fun = generic.X
				case *ast.IndexListExpr:
					fun = generic.X
				}
				if ident := namingIdent(fun); ident != nil {
					called[ident] = true
				}
				if literal, ok := ast.Unparen(x.Fun).(*ast.FuncLit); ok {
					invoked[literal] = true
				}
			}
			return true
		})
		ast.Inspect(file, func(visited ast.Node) bool {
			switch x := visited.(type) {
			case *ast.Ident:
				if n := member(x); n != nil && !called[x] && !handlers[x] {
					fault(n, place{at: x.Pos()}, "its value is taken here")
				}
			case *ast.FuncLit:
				if n := r.c.byLit[x]; n != nil && !invoked[x] {
					if _, held := members[n]; held {
						fault(n, place{at: x.Pos()}, "it is a function literal whose value is taken")
					}
				}
			}
			return true
		})
	}
	for _, n := range slices.SortedFunc(maps.Keys(members), func(x, y *node) int { return strings.Compare(x.name, y.name) }) {
		if n.api || n.fn == nil {
			continue
		}
		switch {
		case n.literal():
			fault(n, place{}, "it is a function literal whose value is taken")
		case r.c.takenAsValue(n):
			fault(n, place{}, "its package takes its value")
		}
		for _, c := range n.calls {
			if c.goes {
				for _, callee := range c.callees {
					if _, held := members[callee]; held {
						fault(callee, place{}, "a go statement of "+n.name+" runs it")
					}
				}
			}
		}
	}
	return faults
}

func (r *run) bindingRoutes(writers map[*node][]string) []finding {
	rule, _ := r.c.pass.Pkg.Scope().Lookup(controllerRuleName).(*types.Const)
	if rule == nil {
		return nil
	}
	declared := map[*routes.Declaration]routes.Declared{}
	for _, each := range r.c.read.Declared {
		declared[each.Declaration] = each
	}
	var layers []*node
	if routeLayers := r.c.apiNode(routeLayersName); routeLayers != nil {
		layers = append(layers, routeLayers)
	}
	var assigned map[string]bool
	reached := map[*node][]string{}
	var faults []finding
	for _, route := range r.c.read.Table.Routes() {
		each, ok := declared[route.Declaration]
		if !ok {
			continue
		}
		fault := func(message string) {
			faults = append(faults, finding{at: each.Call.Pos(), check: checkStop, subject: controllerBindingSubject, message: route.Name() + ": " + message})
		}
		why := each.Alternatives.Unread
		for _, variable := range each.Alternatives.Through {
			if assigned == nil {
				assigned = assignedVars(r.c.prog)
			}
			if assigned[variable.Pkg().Path()+"."+variable.Name()] {
				why = "it takes them from " + variable.Name() + ", which a function assigns"
				break
			}
		}
		if !slices.ContainsFunc(each.Alternatives.Values, func(value constant.Value) bool { return constant.Compare(value, token.EQL, rule.Val()) }) {
			if why != "" {
				fault("the census cannot read whether the controller rule admits it, since " + why + ", so it cannot tell whether a route the rule admits writes " +
					controllerTable + ": write OAuthAlternative and each authority's Alternative as constants, and Authorities as a literal or a package-level " +
					"variable no function assigns")
			}
			continue
		}
		var handler *node
		if each.Handler != nil {
			handler = r.c.nodeOf(each.Handler)
		}
		if handler == nil {
			fault("the controller rule admits it, and the census cannot read its handler, so it cannot tell whether the route writes " + controllerTable)
			continue
		}
		found, read := reached[handler]
		if !read {
			visited := r.walkFrom(route.Name(), append([]*node{handler}, layers...)...).visited
			for _, n := range slices.SortedFunc(maps.Keys(writers), func(x, y *node) int { return strings.Compare(x.name, y.name) }) {
				if visited[n] {
					found = append(found, n.function()+", which "+strings.Join(writers[n], "; "))
				}
			}
			reached[handler] = found
		}
		if len(found) > 0 {
			fault("the controller rule admits it, and the walk from its handler and its layers, every stop entered, reaches " + strings.Join(found, "; and ") +
				". recheckAdmittedController reads the route's binding in " + controllerTable + " again before the write commits and refuses " + controllerStopCode +
				" where it changed, and the site stop of capabilitycensus.Stops holds that refusal only while no route the rule admits reaches a writer of the " +
				"binding: take the call off the route or the route off the controller rule, or take the site stop off, and the census then holds the judges to the refusal")
		}
	}
	return faults
}
