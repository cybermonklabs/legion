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
	controllerRuleName = "controllerRule"
	controllerTable    = "project_controllers"
)

var controllerTableWord = regexp.MustCompile(sqltext.TablePattern(controllerTable))

var projectDelete = regexp.MustCompile(deletePattern("projects"))

func (r *run) controllerBindingFaults() []finding {
	rule, _ := r.c.pass.Pkg.Scope().Lookup(controllerRuleName).(*types.Const)
	if rule == nil {
		return nil
	}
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

const controllerBindingSubject = "controller-binding"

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

func (a alternativeReading) isRule(value ast.Expr) (bool, string) {
	held := a.c.pass.TypesInfo.Types[value].Value
	if held == nil {
		return false, "it names an alternative that is no constant"
	}
	return constant.Compare(held, token.EQL, a.rule.Val()), ""
}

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
