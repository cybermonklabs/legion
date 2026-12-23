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

	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/routes"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

const (
	// controllerRuleName is package api's constant a route names, as its OAuthAlternative or an
	// authority's Alternative, for the controller rule.
	controllerRuleName = "controllerRule"
	// controllerTable is the table whose row the controller rule's commit step reads again under a
	// lock (recheckAdmittedController). The site stop of that step's refusal holds it as one only
	// another writer's change can cause, which is true only while no route the rule admits writes
	// the row itself: in its handler, in its layers, or in a before-commit step either installs.
	controllerTable = "project_controllers"
)

// controllerTableWord matches a text that names controllerTable; only such a text is parsed.
var controllerTableWord = regexp.MustCompile(sqltext.TablePattern(controllerTable))

// projectDelete matches a delete or a truncate of projects, whose foreign key deletes the
// project's row of controllerTable with it (on delete cascade).
var projectDelete = regexp.MustCompile(deletePattern("projects"))

// controllerBindingFaults is the fault of each route that names the controller rule whose handler
// or routeLayers can send a statement that writes controllerTable, and of each route the census
// cannot read the rule of. The walk enters every stop, since a stop excuses a refusal and not a
// write, and enters a function where a call is handed it, so a step store.WithBeforeCommit or
// store.WithBeforeRequestWriteCommit takes is read wherever it is installed.
func (r *run) controllerBindingFaults() []finding {
	rule, _ := r.c.pass.Pkg.Scope().Lookup(controllerRuleName).(*types.Const)
	if rule == nil {
		return nil
	}
	// The walk keeps what it cannot follow apart from the census's own reading of the calls, which
	// reports each unread call a route's walk enters and each table entry no walk meets: this walk
	// enters what the stops cut off, and its reading must neither add to nor satisfy those.
	unread := *r.unread
	unread.shapes, unread.findings, unread.met, unread.unresolved = map[*call]*shape{}, map[finding]bool{}, map[string]bool{}, nil
	unstopped := *r
	unstopped.stops, unstopped.unread = stops{}, &unread
	layers := r.c.apiNode(routeLayersName)
	reading := r.c.alternatives(rule)
	declared := map[*routes.Declaration]routes.Declared{}
	for _, each := range r.c.read.Declared {
		declared[each.Declaration] = each
	}
	writesOf := map[*node][]string{}
	walked := map[*node][]string{}
	var faults []finding
	for _, route := range r.c.read.Table.Routes() {
		each, ok := declared[route.Declaration]
		if !ok {
			continue
		}
		fault := func(message string) {
			faults = append(faults, finding{at: each.Call.Pos(), check: checkStop, subject: controllerBindingSubject, message: route.Name() + ": " + message})
		}
		names, why := reading.namesControllerRule(each.Fields)
		if why != "" {
			fault("the census cannot read whether the controller rule admits it, since " + why + ", so it cannot tell whether a route the rule admits writes " +
				controllerTable + ": write OAuthAlternative and each authority's Alternative as constants, and Authorities as a literal or a package-level " +
				"variable no function assigns")
			continue
		}
		if !names {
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
		writes, read := walked[handler]
		if !read {
			origins := []*node{handler}
			if layers != nil {
				origins = append(origins, layers)
			}
			w := unstopped.walkFrom(route.Name(), origins...)
			for _, n := range slices.SortedFunc(maps.Keys(w.visited), func(x, y *node) int { return strings.Compare(x.name, y.name) }) {
				if _, held := writesOf[n]; !held {
					writesOf[n] = r.c.controllerWrites(n)
				}
				writes = append(writes, writesOf[n]...)
			}
			walked[handler] = writes
		}
		if len(writes) > 0 {
			fault("the controller rule admits it, and its handler or its layers run " + strings.Join(writes, "; ") + ", which writes " + controllerTable +
				", the row recheckAdmittedController reads again before the write commits: its site stop holds that refusal only while no route the rule " +
				"admits writes the row, so take the write off the route, or take the stop off (capabilitycensus.Stops)")
		}
	}
	return faults
}

// controllerBindingSubject is the subject of controllerBindingFaults' findings.
const controllerBindingSubject = "controller-binding"

// controllerWrites is each place n's own body sends a statement that writes controllerTable, as
// "<function> at <path>:<line>": a function of package api by each text the fold reads in its
// syntax, any other by the SQL its summary keeps of each statement it sends.
func (c *checker) controllerWrites(n *node) []string {
	var found []string
	sends := func(at, text string) {
		if writesController(text) {
			found = append(found, n.name+" at "+at)
		}
	}
	switch {
	case n.api:
		if n.body == nil {
			return nil
		}
		fold := c.pass.ResultOf[sqltext.Analyzer].(*sqltext.Result)
		ast.Inspect(n.body, func(visited ast.Node) bool {
			if _, literal := visited.(*ast.FuncLit); literal {
				return false
			}
			expression, ok := visited.(ast.Expr)
			if !ok {
				return true
			}
			text, ok := fold.Text(expression)
			if !ok {
				return true
			}
			sends(c.place(expression.Pos()), sqltext.Collapse(text))
			return false
		})
	case n.fn != nil:
		sent := func(at program.Pos, sql *program.SQL) {
			if sql == nil {
				return
			}
			texts := sql.Texts
			if sql.Known {
				texts = []string{sql.Text}
			}
			site := n.fn.Package.Site(at)
			for _, text := range texts {
				sends(site.Path+":"+strconv.Itoa(site.Line), text)
			}
		}
		for _, pool := range n.fn.Function.Pools {
			sent(pool.At, pool.SQL)
		}
		for _, each := range n.fn.Function.Interfaces {
			sent(each.At, &each.SQL)
		}
		for _, call := range n.fn.Function.Outside {
			sent(call.At, call.SQL)
		}
	}
	return found
}

// writesController reports whether text, a statement's collapsed text, writes controllerTable: as
// Postgres's parser reads it, or, where the parser does not read it, where Postgres's scanner reads
// a write's keyword in a text that names the table; or deletes a project, which deletes its row.
func writesController(text string) bool {
	text = uncommented(text)
	if projectDelete.MatchString(text) {
		return true
	}
	if !controllerTableWord.MatchString(text) {
		return false
	}
	if relations := relationsOf(text); relations.parsed {
		return slices.Contains(relations.writes, controllerTable)
	}
	return scannedWrite(text)
}

// alternativeReading reads whether a route declaration names the controller rule: rule, package
// api's constant for it; values, each package-level variable of package api's non-test files by
// its declared value; and assigned, each package-level variable of the program a function assigns
// or takes the address of, whose declared value it may no longer hold.
type alternativeReading struct {
	c        *checker
	rule     *types.Const
	values   map[*types.Var]ast.Expr
	assigned map[string]bool
}

func (c *checker) alternatives(rule *types.Const) alternativeReading {
	reading := alternativeReading{c: c, rule: rule, values: map[*types.Var]ast.Expr{}, assigned: map[string]bool{}}
	for name, value := range astread.Vars(c.files) {
		if variable, ok := c.pass.TypesInfo.Defs[name].(*types.Var); ok {
			reading.values[variable] = value
		}
	}
	for _, pkg := range c.prog.Packages {
		for _, name := range pkg.AssignedVars {
			reading.assigned[name] = true
		}
	}
	return reading
}

// namesControllerRule reports whether fields, a route declaration's, name the rule as its
// OAuthAlternative or as the Alternative of one of its Authorities; why is what the census cannot
// read of them, "" where it reads them all.
func (a alternativeReading) namesControllerRule(fields map[string]ast.Expr) (names bool, why string) {
	if value, ok := fields["OAuthAlternative"]; ok {
		if names, why := a.isRule(value); names || why != "" {
			return names, why
		}
	}
	value, ok := fields["Authorities"]
	if !ok {
		return false, ""
	}
	list, why := a.literal(value)
	if why != "" {
		return false, "its Authorities " + why
	}
	for _, element := range list.Elts {
		authority, why := a.literal(element)
		if why != "" {
			return false, "an authority of it " + why
		}
		for _, field := range authority.Elts {
			pair, ok := field.(*ast.KeyValueExpr)
			if !ok {
				return false, "an authority of it names its fields by no key"
			}
			if key, ok := pair.Key.(*ast.Ident); !ok || key.Name != "Alternative" {
				continue
			}
			if names, why := a.isRule(pair.Value); names || why != "" {
				return names, why
			}
		}
	}
	return false, ""
}

// isRule reports whether value, a constant, is the rule; why says it is no constant.
func (a alternativeReading) isRule(value ast.Expr) (bool, string) {
	held := a.c.pass.TypesInfo.Types[value].Value
	if held == nil {
		return false, "it names an alternative that is no constant"
	}
	return constant.Compare(held, token.EQL, a.rule.Val()), ""
}

// literal is expression as a composite literal, read through each package-level variable no
// function assigns to the value its declaration gives it; why says where it is none.
func (a alternativeReading) literal(expression ast.Expr) (*ast.CompositeLit, string) {
	const none = "is no composite literal, nor a package-level variable that holds one"
	seen := map[*types.Var]bool{}
	for {
		switch x := ast.Unparen(expression).(type) {
		case *ast.CompositeLit:
			return x, ""
		case *ast.Ident:
			variable, _ := a.c.pass.TypesInfo.Uses[x].(*types.Var)
			value, declared := a.values[variable]
			switch {
			case !declared || seen[variable]:
				return nil, none
			case a.assigned[variable.Pkg().Path()+"."+variable.Name()]:
				return nil, "is held in " + variable.Name() + ", which a function assigns"
			}
			seen[variable] = true
			expression = value
		default:
			return nil, none
		}
	}
}
