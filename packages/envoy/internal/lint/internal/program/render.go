package program

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// String renders the program, one package after another, " | " between two: "<path in the
// module> (declares <Declared>, imports <its imports of the module>, copy lock <CopyLock>, bodies
// <Bodies, each less the module's path>, codes <each of Codes as <variable>=<function>(<its
// arguments quoted>)>): <function>; …", then each type of Types as "type <name>
// {<the names of the methods a call runs something through>}" and each store as "store <variable
// or field> {<what it holds>}". A function is "<name> {<effects, parameters and calls>}", a
// literal named "<declaring name>.func@<line>", and "in <holder>" and "goes" first where its holder
// is another literal and where a go statement holds it; a statement sent through an interface is
// "iface <interface>.<method>", "recv <parameter>" where it is sent on one, and its SQL; "assigns
// <parameters>" and "uses <parameter>" with "calls <calls>", "hands <call>:<argument>",
// "unfollowed" and "answers" are its parameters (Function.Assigned, Function.Uses); "renders", "takes writer",
// "takes code" and "unwraps <type>" its shape, and each census site "refusal literal", "refusal
// conversion", "refusal var", "tests type", "tests var", "code", "reads", "access", "matches var",
// "matches type" or "matches unread" with what it
// names, less the module's path, "leaves <how> <type> <target>" (Package.Leaving), or "status
// <what it calls> <reads>" (Package.Writing), and "returns <result> <origins>" where a result that
// is an error or a code comes from (Package.ReturnedText). A call is
// "<index> <what it names>"; then, for a call of an interface method or through a variable or
// field, "-> <what it runs>"; then "after <the calls that can come before it>", "passes <what it
// is passed>", "hands <what the variables or fields it is handed hold>", "field <the receiver's
// field>", "go" or "defer", "arg <index> <text>" for each argument Args reads, "inside <argument>"
// and "holds <argument> as <parameter>", where they apply.
func (p *Program) String() string {
	parts := make([]string, 0, len(p.Packages))
	for _, pkg := range p.Packages {
		var functions []string
		for _, fn := range p.nodes[pkg] {
			functions = append(functions, p.render(fn))
		}
		for _, t := range pkg.Types {
			var methods []string
			for _, method := range t.Methods {
				if method.Func != 0 {
					methods = append(methods, method.ID[strings.LastIndex(method.ID, ".")+1:])
				}
			}
			functions = append(functions, "type "+pkg.Name+"."+t.Name+" {"+strings.Join(methods, " ")+"}")
		}
		for _, store := range pkg.Stores {
			var values []string
			for _, value := range store.Values {
				for _, fn := range p.resolve(pkg, value) {
					values = append(values, short(fn))
				}
			}
			for _, param := range store.Params {
				if fn := p.function(pkg, param.Func); fn != nil {
					values = append(values, fmt.Sprintf("param %d of %s", param.Param, short(fn)))
				}
			}
			for _, result := range store.Results {
				if fn := p.function(pkg, result.Func); fn != nil {
					values = append(values, fmt.Sprintf("result %d of call %d of %s", result.Result, result.Call-1, short(fn)))
				}
			}
			for _, copied := range store.Copies {
				values = append(values, "copy "+strings.TrimPrefix(pkg.Strings[copied], report.ModulePath+"/"))
			}
			if store.Inert {
				values = append(values, "inert")
			}
			if store.Open {
				values = append(values, "open")
			}
			functions = append(functions, "store "+strings.TrimPrefix(pkg.Strings[store.Var], report.ModulePath+"/")+" {"+strings.Join(values, " ")+"}")
		}
		for _, sentinel := range pkg.Sentinels {
			var from []string
			for _, read := range sentinel.From {
				from = append(from, pkg.readText(read))
			}
			functions = append(functions, "sentinel "+strings.TrimPrefix(pkg.Strings[sentinel.Var], report.ModulePath+"/")+" "+strings.Join(from, " or "))
		}
		header := fmt.Sprintf("%s (declares %d", strings.TrimPrefix(strings.TrimPrefix(pkg.Path, report.ModulePath), "/"), pkg.Declared)
		if len(pkg.Imports) > 0 {
			var imports []string
			for _, imported := range pkg.Imports {
				imports = append(imports, strings.TrimPrefix(imported.Path, report.ModulePath+"/"))
			}
			header += ", imports " + strings.Join(imports, " ")
		}
		if pkg.CopyLock != "" {
			header += ", copy lock " + strconv.Quote(pkg.CopyLock)
		}
		if len(pkg.Bodies) > 0 {
			header += ", bodies " + strings.ReplaceAll(strings.Join(pkg.Bodies, " "), report.ModulePath+"/", "")
		}
		if len(pkg.Codes) > 0 {
			var codes []string
			for _, code := range pkg.Codes {
				var args []string
				for _, argument := range code.Args {
					args = append(args, strconv.Quote(argument))
				}
				codes = append(codes, code.Var+"="+code.Form+"("+strings.Join(args, " ")+")")
			}
			header += ", codes " + strings.Join(codes, " ")
		}
		header += ")"
		if len(functions) > 0 {
			header += ": " + strings.Join(functions, "; ")
		}
		parts = append(parts, header)
	}
	return strings.Join(parts, " | ")
}

// short is fn's name in a rendering: its Func.Name, a literal's as "<declaring name>.func@<line>".
func short(fn *Func) string {
	if fn.Function.Name != "" {
		return fn.Name
	}
	where := fn.Package.Name
	if fn.Declaring != nil {
		where = fn.Declaring.Name
	}
	return fmt.Sprintf("%s.func@%d", where, fn.Function.At.Line)
}

// render is one function of String.
func (p *Program) render(fn *Func) string {
	f := fn.Function
	var items []string
	if fn.Within != nil && fn.Within != fn.Declaring {
		items = append(items, "in "+short(fn.Within))
	}
	if f.Goes {
		items = append(items, "goes")
	}
	for _, statement := range f.Statements {
		for _, kind := range []struct {
			kind StatementKind
			name string
		}{{AdvisoryLock, "lock"}, {PendingRow, "pending"}, {EventInsert, "event"}} {
			if statement.Kinds&kind.kind != 0 {
				items = append(items, kind.name)
			}
		}
	}
	sql := func(statement SQL) string {
		switch {
		case statement.Param >= 0:
			return fmt.Sprintf(" param %d", statement.Param)
		case statement.Known:
			return " " + strconv.Quote(statement.Text)
		}
		return " unread"
	}
	for _, pool := range f.Pools {
		item := "pool " + pool.Receiver[strings.LastIndex(pool.Receiver, "/")+1:] + "." + pool.Method
		if pool.ReadOnly {
			item += " readonly"
		}
		if pool.SQL != nil {
			item += sql(*pool.SQL)
		}
		items = append(items, item)
	}
	for _, statement := range f.Interfaces {
		method := fn.Package.Strings[statement.Method]
		item := "iface " + method[strings.LastIndex(method, "/")+1:]
		if statement.Receiver >= 0 {
			item += fmt.Sprintf(" recv %d", statement.Receiver)
		}
		items = append(items, item+sql(statement.SQL))
	}
	if len(f.Assigned) > 0 {
		items = append(items, "assigns "+strings.Trim(fmt.Sprint(f.Assigned), "[]"))
	}
	for _, use := range f.Uses {
		item := fmt.Sprintf("uses %d", use.Param)
		if len(use.Calls) > 0 {
			item += " calls " + strings.Trim(fmt.Sprint(use.Calls), "[]")
		}
		for _, hand := range use.Hands {
			item += fmt.Sprintf(" hands %d:%d", hand.Call, hand.Arg)
		}
		if !use.Followed {
			item += " unfollowed"
		}
		if use.Answers {
			item += " answers"
		}
		items = append(items, item)
	}
	for _, read := range f.RawQueries {
		items = append(items, "rawquery "+read.Name)
	}
	for _, build := range f.Builds {
		items = append(items, "builds "+build.Name)
	}
	for range f.Projections {
		items = append(items, "projection")
	}
	for _, write := range f.RuntimeWrites {
		items = append(items, "runtime "+write.Verb+" "+write.Table)
	}
	for _, write := range f.StoreWrites {
		items = append(items, "storewrite "+write.Name)
	}
	for range f.DecisionChecks {
		items = append(items, "decisioncheck")
	}
	for _, mark := range []struct {
		shape Shape
		name  string
	}{{Renders, "renders"}, {TakesWriter, "takes writer"}, {TakesCode, "takes code"}} {
		if f.Shape&mark.shape != 0 {
			items = append(items, mark.name)
		}
	}
	if f.Unwraps > 0 {
		items = append(items, "unwraps "+strings.TrimPrefix(fn.Package.Strings[f.Unwraps-1], report.ModulePath+"/"))
	}
	kinds := map[CensusKind]string{
		ErrorLiteral: "refusal literal", ErrorConversion: "refusal conversion", ErrorVar: "refusal var", TestsType: "tests type",
		TestsVar: "tests var", NamesCode: "code", ReadsRows: "reads", CallsAccess: "access", MatchesVar: "matches var", MatchesType: "matches type",
		MatchesUnread: "matches unread",
	}
	for _, site := range f.Census {
		switch site.Kind {
		case LeavesError:
			items = append(items, "leaves "+fn.Package.Leaving(site))
			continue
		case WritesStatus:
			items = append(items, fn.Package.Writing(site))
			continue
		}
		items = append(items, kinds[site.Kind]+" "+strings.TrimPrefix(fn.Package.Strings[site.Name], report.ModulePath+"/"))
	}
	for _, returned := range f.Returns {
		items = append(items, fn.Package.ReturnedText(returned))
	}
	for _, variable := range f.Assigns {
		items = append(items, "changes "+strings.TrimPrefix(fn.Package.Strings[variable], report.ModulePath+"/"))
	}
	for index, site := range fn.Calls {
		name := site.Name
		switch {
		case name != "":
		case site.Call.Names.Func > 0 && len(site.Named) == 1:
			// A literal called in place.
			name = short(site.Named[0])
		default:
			name = site.Call.Expr
		}
		item := fmt.Sprintf("%d %s", index, name)
		if site.Call.Names.Interface > 0 || site.Call.Var > 0 {
			// What a call of an interface method or through a variable runs is the closure's to
			// say; what a call of a function runs is that function.
			runs := []string{}
			for target := range site.Runs() {
				runs = append(runs, short(target))
			}
			if len(runs) == 0 {
				runs = append(runs, "nothing")
			}
			item += " -> " + strings.Join(runs, " ")
		}
		if len(site.Call.After) > 0 {
			var before []string
			for _, earlier := range site.Before() {
				before = append(before, fmt.Sprint(slices.Index(fn.Calls, earlier)))
			}
			item += " after " + strings.Join(before, " ")
		}
		if len(site.Passed) > 0 {
			var passed []string
			for _, target := range site.Passed {
				passed = append(passed, short(target))
			}
			item += " passes " + strings.Join(passed, " ")
		}
		if len(site.Handed) > 0 {
			var handed []string
			for _, target := range site.Handed {
				handed = append(handed, short(target))
			}
			item += " hands " + strings.Join(handed, " ")
		}
		if site.Field != "" {
			item += " field " + strings.TrimPrefix(site.Field, report.ModulePath+"/")
		}
		if site.Call.Flags&InGo != 0 {
			item += " go"
		}
		if site.Call.Flags&InDefer != 0 {
			item += " defer"
		}
		if site.Call.Flags&InExit != 0 {
			item += " exit"
		}
		for _, argument := range site.Call.Args {
			text := "unread"
			if argument.Known {
				text = strconv.Quote(argument.Text)
			}
			item += fmt.Sprintf(" arg %d %s", argument.Index, text)
		}
		for _, inside := range site.Call.Inside {
			item += fmt.Sprintf(" inside %d", inside)
		}
		for _, held := range site.Call.Holds {
			item += fmt.Sprintf(" holds %d as %d", held.Arg, held.Param)
		}
		for _, argument := range site.Call.Errors {
			var from []string
			for _, read := range argument.From {
				from = append(from, fn.Package.readText(read))
			}
			item += fmt.Sprintf(" error %d %s", argument.Index, strings.Join(from, " or "))
		}
		items = append(items, item)
	}
	return short(fn) + " {" + strings.Join(items, ", ") + "}"
}
