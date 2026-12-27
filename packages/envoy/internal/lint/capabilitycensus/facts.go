package capabilitycensus

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"go/ast"
	"go/printer"
	"go/token"
	"go/types"
	"maps"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

// Facts are the facts of the module's code and of its schema that a route stop's reason leans on,
// each of which the census or package schemaclaims holds the module to, so an edit that breaks one
// fails until the stop is read again. A table no statement deletes a row of is no stop's own fact:
// Census.Undeleted lists it.
type Facts struct {
	Code        map[string]string
	ForeignKeys []ForeignKey
}

// RouteFacts are the route-stop limits checked in every lower-package pass.
type RouteFacts struct {
	Deleters, Inserters map[string][]string
	Callers             map[string][]string
}

// DeletedTables are the tables whose deletes the census limits, sorted.
func (census Census) DeletedTables() []string {
	tables := slices.Collect(maps.Keys(census.Undeleted))
	for _, stops := range census.RouteFacts {
		for _, facts := range stops {
			tables = append(tables, slices.Collect(maps.Keys(facts.Deleters))...)
		}
	}
	slices.Sort(tables)
	return slices.Compact(tables)
}

func (c *checker) staleFacts(table Census) []finding {
	var code *builtCode
	var faults []finding
	for _, route := range slices.Sorted(maps.Keys(table.Routes)) {
		for _, function := range slices.Sorted(maps.Keys(table.Routes[route])) {
			pins := table.Routes[route][function].Facts.Code
			for _, name := range slices.Sorted(maps.Keys(pins)) {
				if code == nil {
					code = newBuiltCode(c.prog)
				}
				fault := func(message string) {
					if named := c.named[function]; len(named) > 0 {
						faults = append(faults, c.findingAt(named[0], checkStop, message))
						return
					}
					faults = append(faults, c.staleAt(function, checkStop, message))
				}
				now, found := code.pinned(name)
				switch {
				case !found:
					fault("its stop on " + route + " pins the code of " + name + ", which is no one function or package-level declaration of the program: " +
						"point the pin at the code the stop's reason reads (Stops in internal/dispatch/api/capability_census*.go), or take the stop off")
				case now != pins[name]:
					fault("its stop on " + route + " pins the code of " + name + " as " + pins[name] + ", and that code now hashes to " + now + ": read again " +
						name + " and the code its statements' text is built from, and pin its hash (Stops in internal/dispatch/api/capability_census*.go) where the stop's reason holds for it, " +
						"or take the stop off")
				}
			}
		}
	}
	for _, route := range slices.Sorted(maps.Keys(table.RouteFacts)) {
		for _, function := range slices.Sorted(maps.Keys(table.RouteFacts[route])) {
			fault := func(message string) {
				if named := c.named[function]; len(named) > 0 {
					faults = append(faults, c.findingAt(named[0], checkStop, message))
					return
				}
				faults = append(faults, c.staleAt(function, checkStop, message))
			}
			facts := table.RouteFacts[route][function]
			if _, found := table.Routes[route][function]; !found {
				fault("Census.RouteFacts names its stop on " + route +
					", and Census.Routes has no matching stop: point the facts at the stop whose reason needs them, or take them off")
			}
			if len(facts.Deleters)+len(facts.Inserters)+len(facts.Callers) == 0 {
				fault("Census.RouteFacts names its stop on " + route +
					" with no Deleters, Inserters or Callers: list the limits its reason leans on, or take the entry off")
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(table.Undeleted)) {
		if len(table.Undeleted[name]) == 0 {
			faults = append(faults, finding{check: checkStop, subject: name, message: "Census.Undeleted lists it with no stop or state that leans on " +
				"no statement deleting its rows: name each one, or take the table off the list"})
		}
	}
	return faults
}

func shortName(full string) string {
	return full[strings.LastIndex(full, "/")+1:]
}

type tableWrite struct {
	verb, table string
	pattern     *regexp.Regexp
	allowed     []string
	claim       string
}

var formatDelete = regexp.MustCompile(`\b(?:delete from|truncate(?: table)?) (?:only )?%`)

var deleteHead = regexp.MustCompile(`\b(?:delete from|truncate(?: table)?)(?: only)? ?$`)

var tableWord = regexp.MustCompile(`^\s*"?[a-z_]`)

func factTablePattern(table string) string {
	return sqltext.TablePattern(table) + `(?:[^.]|$)`
}

func deletePattern(table string) string {
	return `\b(?:delete from (?:only )?|truncate (?:table )?(?:only )?(?:[a-z0-9_."]+(?: \*)?, ?)*)` + factTablePattern(table)
}

func writes(table Census) []tableWrite {
	var found []tableWrite
	for _, name := range slices.Sorted(maps.Keys(table.Undeleted)) {
		found = append(found, tableWrite{verb: "delete", table: name, pattern: regexp.MustCompile(deletePattern(name)),
			claim: strings.Join(table.Undeleted[name], ", ") + " lean on no statement of the module deleting a row of it (Census.Undeleted)"})
	}
	for _, route := range slices.Sorted(maps.Keys(table.RouteFacts)) {
		for _, function := range slices.Sorted(maps.Keys(table.RouteFacts[route])) {
			facts := table.RouteFacts[route][function]
			for _, name := range slices.Sorted(maps.Keys(facts.Deleters)) {
				found = append(found, tableWrite{verb: "delete", table: name, pattern: regexp.MustCompile(deletePattern(name)), allowed: facts.Deleters[name],
					claim: "the stop of " + function + " on " + route + " claims that only " + strings.Join(facts.Deleters[name], " and ") + " may delete its rows"})
			}
			for _, name := range slices.Sorted(maps.Keys(facts.Inserters)) {
				found = append(found, tableWrite{verb: "insert", table: name, pattern: regexp.MustCompile(`\binsert into ` + factTablePattern(name)),
					allowed: facts.Inserters[name],
					claim:   "the stop of " + function + " on " + route + " claims that only " + strings.Join(facts.Inserters[name], " and ") + " may insert its rows"})
			}
		}
	}
	return found
}

func factFaults(pass *analysis.Pass, table Census) {
	if strings.HasSuffix(pass.Pkg.Name(), "test") || !serverCode(pass.Pkg.Path()) {
		return
	}
	limits := writes(table)
	type callers struct {
		allowed []string
		claim   string
	}
	called := map[string][]callers{}
	for _, route := range slices.Sorted(maps.Keys(table.RouteFacts)) {
		for _, function := range slices.Sorted(maps.Keys(table.RouteFacts[route])) {
			for name, allowed := range table.RouteFacts[route][function].Callers {
				called[name] = append(called[name], callers{allowed: allowed, claim: "the stop of " + function + " on " + route + " claims that " +
					mayDo("call it", allowed)})
			}
		}
	}
	name := func(function string) string {
		if function == "" {
			return pass.Pkg.Name()
		}
		return pass.Pkg.Name() + "." + function
	}
	fold := pass.ResultOf[sqltext.Analyzer].(*sqltext.Result)
	for _, file := range fold.Files {
		if file.Test || len(limits) == 0 {
			continue
		}
		for _, statement := range file.Statements() {
			holder := name(statement.Function)
			if statement.Function == "" && statement.Value != "" {
				holder = name(statement.Value)
			}
			byPath := pass.Pkg.Path() + strings.TrimPrefix(holder, pass.Pkg.Name())
			for _, limit := range limits {
				if slices.Contains(limit.allowed, holder) && table.means(holder, pass.Pkg.Path()) || slices.Contains(limit.allowed, byPath) ||
					!limit.pattern.MatchString(statement.Text) {
					continue
				}
				report.Reportf(pass, statement.Expr.Pos(), "%s: %s: it %ss rows of %s, and %s: take the statement out, or read the claim "+
					"(Census.RouteFacts and Census.Undeleted, lower_tables.go) and each reason that leans on it again", checkStop, holder, limit.verb, limit.table, limit.claim)
			}
		}
	}
	if slices.ContainsFunc(limits, func(limit tableWrite) bool { return limit.verb == "delete" }) {
		unreadDeleteFaults(pass, table, name)
	}
	if len(called) == 0 {
		return
	}
	for _, file := range pass.Files {
		if strings.HasSuffix(pass.Fset.File(file.Pos()).Name(), "_test.go") {
			continue
		}
		if _, ok := report.SiteOf(pass, file.Package); !ok {
			continue
		}
		for _, declared := range file.Decls {
			holder := pass.Pkg.Name()
			if fn, ok := declared.(*ast.FuncDecl); ok {
				holder = name(astread.FuncName(fn))
			}
			ast.Inspect(declared, func(visited ast.Node) bool {
				ident, ok := visited.(*ast.Ident)
				if !ok {
					return true
				}
				used, ok := pass.TypesInfo.Uses[ident].(*types.Func)
				if !ok || used.Pkg() == nil || !report.InModule(used.Pkg().Path()) {
					return true
				}
				callee := funcName(used.Origin())
				if !table.means(callee, used.Pkg().Path()) {
					return true
				}
				for _, limit := range called[callee] {
					if callee == holder || slices.Contains(limit.allowed, holder) && table.means(holder, pass.Pkg.Path()) {
						continue
					}
					report.Reportf(pass, ident.Pos(), "%s: %s: it calls %s, and %s: read the stop again, and name the caller in its facts "+
						"(Census.RouteFacts, lower_tables.go) only where its reason holds for it", checkStop, holder, callee, limit.claim)
				}
				return true
			})
		}
	}
}

// UnreadDelete is why a function's deletes or truncates of a table it names at run time touch no
// table Stops limits the deletes of, and Code, the hash of the code of each function or
// package-level declaration of its package that reason reads, by the census's name
// (declarationHash): the function's own, and that of the code that gives the table's name.
type UnreadDelete struct {
	Reason string
	Code   map[string]string
}

func unreadDeleteFaults(pass *analysis.Pass, table Census, name func(string) string) {
	unread := table.UnreadDeletes
	fold := pass.ResultOf[sqltext.Analyzer].(*sqltext.Result)
	found := map[string]bool{}
	declarations := map[string]ast.Node{}
	fault := func(at token.Pos, holder string) {
		found[holder] = true
		if _, listed := unread[holder]; listed {
			return
		}
		report.Reportf(pass, at, "%s: %s: it deletes rows of a table it names at run time, which the census cannot read, while Stops limits who "+
			"deletes rows: spell the table in the statement's text, or list the function in Census.UnreadDeletes (capability_census_unread_deletes.go "+
			"in the function's own package, named in its srcs, or Stops.UnreadDeletes in internal/dispatch/api/capability_census*.go for package api) "+
			"with why no table it can name is one Stops limits the deletes of, pinning its code and the code that gives the table's name", checkStop, holder)
	}
	for _, file := range fold.Files {
		if file.Test {
			continue
		}
		for _, statement := range file.Statements() {
			if formatDelete.MatchString(statement.Text) {
				holder := name(statement.Function)
				if statement.Function == "" && statement.Value != "" {
					holder = name(statement.Value)
				}
				fault(statement.Expr.Pos(), holder)
			}
		}
		for _, declared := range file.Syntax.Decls {
			holder := name("")
			switch x := declared.(type) {
			case *ast.FuncDecl:
				holder = name(astread.FuncName(x))
				declarations[holder] = &ast.FuncDecl{Recv: x.Recv, Name: x.Name, Type: x.Type, Body: x.Body}
			case *ast.GenDecl:
				for _, spec := range x.Specs {
					if value, ok := spec.(*ast.ValueSpec); ok {
						for _, each := range value.Names {
							declarations[name(each.Name)] = &ast.GenDecl{Tok: x.Tok, Specs: []ast.Spec{&ast.ValueSpec{Names: value.Names, Type: value.Type, Values: value.Values}}}
						}
					}
				}
			}
			ast.Inspect(declared, func(visited ast.Node) bool {
				sum, ok := visited.(*ast.BinaryExpr)
				if !ok || sum.Op != token.ADD {
					return true
				}
				if left, ok := fold.Text(sum.X); !ok || !deleteHead.MatchString(sqltext.Collapse(left)) {
					return true
				}
				if _, ok := fold.Text(sum.Y); ok || tableWord.MatchString(strings.ToLower(sqltext.LiteralsWithin(sum.Y))) {
					return true
				}
				fault(sum.Pos(), holder)
				return true
			})
		}
	}
	for _, function := range slices.Sorted(maps.Keys(unread)) {
		declared := declarations[function]
		if declared == nil {
			report.Absence(pass, token.NoPos, "%s: %s: Census.UnreadDeletes lists it, and package %s declares no function of that name: take the entry off",
				checkStop, function, pass.Pkg.Name())
			continue
		}
		if unread[function].Reason == "" {
			report.Reportf(pass, declared.Pos(), "%s: %s: Census.UnreadDeletes gives no reason: say why no table it can name is one Stops limits the deletes of",
				checkStop, function)
		}
		if unread[function].Code[function] == "" {
			report.Reportf(pass, declared.Pos(), "%s: %s: Census.UnreadDeletes pins no code of its own function: pin its hash beside the reason",
				checkStop, function)
		}
		if !found[function] {
			report.Reportf(pass, declared.Pos(), "%s: %s: Census.UnreadDeletes lists it, and it deletes no table it names at run time: take the entry off",
				checkStop, function)
		}
		pins := unread[function].Code
		for _, pinned := range slices.Sorted(maps.Keys(pins)) {
			switch held := declarations[pinned]; {
			case held == nil:
				report.Reportf(pass, declared.Pos(), "%s: %s: its entry of Census.UnreadDeletes pins the code of %s, which is no declaration of package %s: "+
					"pin the code that gives the table's name in the function's own package", checkStop, function, pinned, pass.Pkg.Name())
			case declarationHash(pass.Fset, held) != pins[pinned]:
				report.Reportf(pass, declared.Pos(), "%s: %s: its entry of Census.UnreadDeletes pins the code of %s as %s, and that code now hashes to %s: "+
					"read again which tables it can name, and pin its hash where the entry's reason holds for it", checkStop, function, pinned, pins[pinned],
					declarationHash(pass.Fset, held))
			}
		}
	}
}

func declarationHash(fset *token.FileSet, node ast.Node) string {
	var text bytes.Buffer
	if err := printer.Fprint(&text, fset, node); err != nil {
		return ""
	}
	sum := sha256.Sum256(text.Bytes())
	return hex.EncodeToString(sum[:8])
}

func serverCode(path string) bool {
	return path == serverPath || strings.HasPrefix(path, report.ModulePath+"/internal/dispatch/")
}

func mayDo(what string, allowed []string) string {
	if len(allowed) == 0 {
		return "no function of the module may " + what
	}
	return "only " + strings.Join(allowed, " and ") + " may " + what
}

func scopedEscapes(pass *analysis.Pass, table Census) {
	scoped := table.RequestScoped
	if len(scoped) == 0 || strings.HasSuffix(pass.Pkg.Name(), "test") {
		return
	}
	var files []*ast.File
	for _, file := range pass.Files {
		if !strings.HasSuffix(pass.Fset.File(file.Pos()).Name(), "_test.go") {
			files = append(files, file)
		}
	}
	if len(files) == 0 {
		return
	}
	for _, name := range slices.Sorted(maps.Keys(scoped)) {
		pkg, typeName, _ := strings.Cut(name, ".")
		if _, ok := pass.Pkg.Scope().Lookup(typeName).(*types.TypeName); pkg == pass.Pkg.Name() && table.means(name, pass.Pkg.Path()) && !ok {
			report.Reportf(pass, files[0].Package, "%s: %s: Census.RequestScoped names it, and package %s declares no type of that name: take the entry off, "+
				"or point it at the type", checkStop, name, pkg)
		}
	}
	info := pass.TypesInfo
	fault := func(at token.Pos, t types.Type, how string) {
		if held := scopedIn(t, table, map[types.Type]bool{}); held != "" {
			report.Reportf(pass, at, "%s: %s: a value of it can outlive the run that makes it here, %s, and Census.RequestScoped names it a type only that "+
				"run holds: keep the value in its run, or take the entry off", checkStop, held, how)
		}
	}
	for _, file := range files {
		for _, declared := range file.Decls {
			general, ok := declared.(*ast.GenDecl)
			if !ok {
				continue
			}
			for _, spec := range general.Specs {
				switch spec := spec.(type) {
				case *ast.ValueSpec:
					for _, ident := range spec.Names {
						if object := info.Defs[ident]; object != nil && general.Tok == token.VAR {
							fault(ident.Pos(), object.Type(), "in the package-level variable "+pass.Pkg.Name()+"."+ident.Name)
						}
					}
				case *ast.TypeSpec:
					if _, named := table.scopedType(info.Defs[spec.Name]); named {
						continue
					}
					declaredType := info.TypeOf(spec.Name)
					if declaredType == nil {
						continue
					}
					structure, ok := declaredType.Underlying().(*types.Struct)
					if !ok {
						continue
					}
					for index := range structure.NumFields() {
						field := structure.Field(index)
						fault(field.Pos(), field.Type(), "in the field "+spec.Name.Name+"."+field.Name()+" of a type Census.RequestScoped does not name")
					}
				}
			}
		}
		ast.Inspect(file, func(visited ast.Node) bool {
			switch x := visited.(type) {
			case *ast.ChanType:
				if channel, ok := info.TypeOf(x).(*types.Chan); ok {
					fault(x.Pos(), channel.Elem(), "as the element of a channel")
				}
			case *ast.GoStmt:
				if selector, ok := ast.Unparen(x.Call.Fun).(*ast.SelectorExpr); ok {
					fault(selector.X.Pos(), info.TypeOf(selector.X), "as the receiver of a go statement's call")
				}
				for _, argument := range x.Call.Args {
					fault(argument.Pos(), info.TypeOf(argument), "given to a go statement's call")
				}
				if literal, ok := ast.Unparen(x.Call.Fun).(*ast.FuncLit); ok {
					ast.Inspect(literal.Body, func(inner ast.Node) bool {
						if ident, ok := inner.(*ast.Ident); ok {
							if variable, ok := info.Uses[ident].(*types.Var); ok && (variable.Pos() < literal.Pos() || variable.Pos() >= literal.End()) {
								fault(ident.Pos(), variable.Type(), "captured by a go statement's function literal")
							}
						}
						return true
					})
				}
			}
			return true
		})
	}
}

func scopedIn(t types.Type, table Census, seen map[types.Type]bool) string {
	if t == nil || seen[t] {
		return ""
	}
	seen[t] = true
	switch x := types.Unalias(t).(type) {
	case *types.Named:
		if name, scoped := table.scopedType(x.Obj()); scoped {
			return name
		}
		for index := range x.TypeArgs().Len() {
			if held := scopedIn(x.TypeArgs().At(index), table, seen); held != "" {
				return held
			}
		}
	case *types.Pointer:
		return scopedIn(x.Elem(), table, seen)
	case *types.Slice:
		return scopedIn(x.Elem(), table, seen)
	case *types.Array:
		return scopedIn(x.Elem(), table, seen)
	case *types.Chan:
		return scopedIn(x.Elem(), table, seen)
	case *types.Map:
		if held := scopedIn(x.Key(), table, seen); held != "" {
			return held
		}
		return scopedIn(x.Elem(), table, seen)
	case *types.Struct:
		for index := range x.NumFields() {
			if held := scopedIn(x.Field(index).Type(), table, seen); held != "" {
				return held
			}
		}
	}
	return ""
}
