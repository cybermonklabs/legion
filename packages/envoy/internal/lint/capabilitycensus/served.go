package capabilitycensus

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"go/ast"
	"go/build"
	"go/printer"
	"go/token"
	"go/types"
	"maps"
	"net/http"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/routes"
)

const serverPath = report.ModulePath + "/cmd/dispatch"

func servedHere(pass *analysis.Pass) bool {
	if len(pass.Files) == 0 || slices.ContainsFunc(pass.Files, func(file *ast.File) bool { return isTestFile(pass, file) }) {
		return len(pass.Files) > 0
	}
	found, err := build.ImportDir(filepath.Dir(pass.Fset.File(pass.Files[0].Pos()).Name()), 0)
	return err != nil || len(found.TestGoFiles) == 0
}

func isTestFile(pass *analysis.Pass, file *ast.File) bool {
	return strings.HasSuffix(pass.Fset.File(file.Pos()).Name(), "_test.go")
}

func servedPass(pass *analysis.Pass, table servedTables) error {
	prog := pass.ResultOf[program.Analyzer].(*program.Result).Program()
	byPath := map[string]*program.Package{}
	sentinels := map[string]bool{}
	for _, pkg := range prog.Packages {
		byPath[pkg.Path] = pkg
		for _, each := range pkg.Sentinels {
			sentinels[pkg.Strings[each.Var]] = true
		}
	}
	reach := func(root string) (map[string]bool, []string) {
		reached, queue := map[string]bool{root: true}, []string{root}
		var missing []string
		for len(queue) > 0 {
			path := queue[0]
			queue = queue[1:]
			pkg := byPath[path]
			if pkg == nil {
				missing = append(missing, path)
				continue
			}
			for _, imported := range pkg.Imports {
				if !reached[imported.Path] {
					reached[imported.Path] = true
					queue = append(queue, imported.Path)
				}
			}
		}
		return reached, missing
	}
	served, missing := reach(serverPath)
	api, _ := reach(apiPath)
	for _, path := range slices.Sorted(slices.Values(missing)) {
		report.Absence(pass, 0, "%s: %s: the census cannot load package %s, which the server links: the module-wide checks read every package the server links",
			checkInput, strings.TrimPrefix(serverPath, report.ModulePath+"/"), strings.TrimPrefix(path, report.ModulePath+"/"))
	}
	apiContext := false
	for path := range api {
		apiContext = apiContext || byPath[path] != nil && len(byPath[path].Contexts) > 0
	}
	for _, fn := range prog.Functions {
		if !served[fn.Package.Path] || api[fn.Package.Path] {
			continue
		}
		site := fn.Package.Site(fn.Function.At)
		for _, variable := range fn.Function.Assigns {
			name := fn.Package.Strings[variable]
			short := strings.TrimPrefix(name, report.ModulePath+"/")
			switch {
			case !report.InModule(packageOf(name)):
				program.Report(pass, site, "%s: %s: it changes %s, a package-level variable of a package outside the module: the census reads that package's calls "+
					"as carrying no error a writer maps only while the module keeps none of its state there", checkRule, censusName(fn), short)
			case sentinels[name]:
				program.Report(pass, site, "%s: %s: it assigns %s, a package-level error of the module, after its declaration: the census follows a sentinel "+
					"as the error it was declared with only while no function assigns it", checkRule, censusName(fn), short)
			}
		}
	}
	servedFollows(pass, prog, served, api, pass.ResultOf[routes.Analyzer].(*routes.Result).Table, table)
	mainStores(pass, prog, table)
	depsReadFaults(pass, prog, api, table)
	servedImplementers(pass, prog, served, table)
	if apiContext {
		return nil
	}
	for _, path := range slices.Sorted(maps.Keys(served)) {
		pkg := byPath[path]
		if pkg == nil || api[path] {
			continue
		}
		for _, each := range pkg.Contexts {
			report.Absence(pass, 0, "%s: %s: %s implements context.Context with an Err of its own, and no type of package api's program does: the census reads "+
				"ctx.Err as carrying no mapped error only while no served type declares its own Err", checkRule, strings.TrimPrefix(path, report.ModulePath+"/"),
				strings.TrimPrefix(pkg.Strings[each], report.ModulePath+"/"))
		}
	}
	return nil
}

func servedImplementers(pass *analysis.Pass, prog *program.Program, served map[string]bool, table servedTables) {
	for _, name := range slices.Sorted(maps.Keys(table.Implementers)) {
		methods := interfaceMethods(prog, name)
		if methods == nil {
			report.Absence(pass, 0, "%s: %s: Census.Implementers names it, and the server's program holds no interface of that name: take the entry off, or "+
				"point it at the interface", checkUnread, name)
			continue
		}
		var got []string
		for _, pkg := range prog.Packages {
			if !served[pkg.Path] {
				continue
			}
			for _, each := range pkg.Types {
				if runsMethodOf(pkg, each, methods) {
					got = append(got, pkg.Name+"."+each.Name)
				}
			}
		}
		listed := table.Implementers[name]
		for _, missing := range got {
			if !slices.Contains(listed, missing) {
				report.Absence(pass, 0, "%s: %s: %s implements it with a method that runs something a rule reads, and Census.Implementers does not list it: "+
					"list it, and make package api's program hold it", checkUnread, name, missing)
			}
		}
		for _, extra := range listed {
			if !slices.Contains(got, extra) {
				report.Absence(pass, 0, "%s: %s: Census.Implementers lists %s, which is no type of the server's program whose method of it runs something "+
					"a rule reads: take it off the list", checkUnread, name, extra)
			}
		}
	}
}

func interfaceMethods(prog *program.Program, name string) map[string]string {
	for _, pkg := range prog.Packages {
		for _, each := range pkg.Interfaces {
			if each.Name != name {
				continue
			}
			methods := map[string]string{}
			for _, method := range each.Methods {
				methods[method.ID] = pkg.Strings[method.Sig]
			}
			return methods
		}
	}
	return nil
}

func runsMethodOf(pkg *program.Package, t program.Type, methods map[string]string) bool {
	matched, runs := 0, false
	for _, method := range t.Methods {
		if sig, ok := methods[method.ID]; ok && sig == pkg.Strings[method.Sig] {
			matched++
			runs = runs || method.Func != 0
		}
	}
	return matched == len(methods) && runs
}

func mainStores(pass *analysis.Pass, prog *program.Program, table servedTables) {
	keyer := program.NewKeyer()
	copied := map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(table.DepsFields)) {
		queue := depsFieldKeys(prog, name)
		for len(queue) > 0 {
			key := queue[0]
			queue = queue[1:]
			for _, from := range prog.StoredCopies(key) {
				if _, seen := copied[from]; !seen {
					copied[from] = name
					queue = append(queue, from)
				}
			}
		}
	}
	stores := map[string]map[*ast.FuncDecl]bool{}
	store := func(field types.Object, decl *ast.FuncDecl) {
		variable, ok := field.(*types.Var)
		if !ok || !variable.IsField() || variable.Pkg() == nil {
			return
		}
		key := keyer.Key(variable.Origin())
		name := variable.Pkg().Name() + "." + strings.TrimPrefix(key, variable.Pkg().Path()+".")
		if canonical, ok := depsFieldOfInput(name); ok && variable.Pkg().Path() == apiPath {
			name = canonical
		}
		if entry, ok := copied[key]; ok {
			name = entry
		}
		if _, named := table.DepsFields[name]; !named {
			return
		}
		if stores[name] == nil {
			stores[name] = map[*ast.FuncDecl]bool{}
		}
		stores[name][decl] = true
	}
	for _, file := range pass.Files {
		if isTestFile(pass, file) {
			continue
		}
		for _, each := range file.Decls {
			decl, ok := each.(*ast.FuncDecl)
			if !ok || decl.Body == nil {
				continue
			}
			ast.Inspect(decl.Body, func(visited ast.Node) bool {
				switch x := visited.(type) {
				case *ast.AssignStmt:
					for _, target := range x.Lhs {
						if selector, ok := ast.Unparen(target).(*ast.SelectorExpr); ok {
							if selection, ok := pass.TypesInfo.Selections[selector]; ok && selection.Kind() == types.FieldVal {
								store(selection.Obj(), decl)
							}
						}
					}
				case *ast.KeyValueExpr:
					if key, ok := x.Key.(*ast.Ident); ok {
						store(pass.TypesInfo.Uses[key], decl)
					}
				}
				return true
			})
		}
	}
	code := newBuiltCode(prog)
	for _, name := range slices.Sorted(maps.Keys(table.DepsFields)) {
		decls := slices.Collect(maps.Keys(stores[name]))
		got := mainStoresCode(pass, code, decls)
		if got == "" && len(decls) > 0 {
			report.Absence(pass, 0, "%s: %s: Census.MainHashes cannot pin main's functions that store it (%s), whose dependencies the census "+
				"cannot pin: build their statements from constants, declarations nothing assigns and functions of the module", checkUnread, name, mainStoresNames(stores[name]))
			continue
		}
		if pinned, ok := table.MainHashes[name]; ok && pinned == got {
			continue
		}
		report.Absence(pass, 0, "%s: %s: Census.MainHashes pins main's functions that store it at %q, and they hash to %q (%s): read them again against "+
			"the entry's reason in Census.DepsFields, then pin %q", checkUnread, name, table.MainHashes[name], got, mainStoresNames(stores[name]), got)
	}
}

func depsReadFaults(pass *analysis.Pass, prog *program.Program, api map[string]bool, table servedTables) {
	outsideOpen := map[string]bool{}
	for _, pkg := range prog.Packages {
		if api[pkg.Path] {
			continue
		}
		for _, store := range pkg.Stores {
			if store.Open {
				outsideOpen[pkg.Strings[store.Var]] = true
			}
		}
	}
	held := map[*program.Func][]*program.Func{}
	for _, fn := range prog.Functions {
		if fn.Within != nil {
			held[fn.Within] = append(held[fn.Within], fn)
		}
	}
	code := newBuiltCode(prog)
	for _, name := range slices.Sorted(maps.Keys(table.DepsFields)) {
		var roots []*program.Func
		unfollowed := false
		seen := map[string]bool{}
		queue := depsFieldKeys(prog, name)
		for len(queue) > 0 {
			key := queue[0]
			queue = queue[1:]
			if seen[key] {
				continue
			}
			seen[key] = true
			funcs, params, _, _ := prog.StoredIn(key)
			roots = append(roots, funcs...)
			unfollowed = unfollowed || outsideOpen[key] || slices.ContainsFunc(params, func(each program.StoredParamOf) bool { return !api[each.Func.Package.Path] })
			for _, each := range prog.StoredResults(key) {
				if each.Call < 0 || each.Call >= len(each.Func.Calls) {
					unfollowed = true
					continue
				}
				roots = append(roots, slices.Collect(each.Func.Calls[each.Call].Targets())...)
			}
			queue = append(queue, prog.StoredCopies(key)...)
		}
		if unfollowed {
			report.Absence(pass, 0, "%s: %s: main stores in it a parameter or a value Census.DepsReads cannot follow, so no pin holds what it reads: "+
				"store a function main declares, a literal or a call's result", checkUnread, name)
		}
		now := programReads(roots, held, code)
		var unpinnable []string
		for function, hash := range now {
			if hash == "" {
				unpinnable = append(unpinnable, function)
			}
		}
		if len(unpinnable) > 0 {
			slices.Sort(unpinnable)
			report.Absence(pass, 0, "%s: %s: Census.DepsReads cannot pin %s, whose dependencies the census cannot pin: build "+
				"their statements from constants, declarations nothing assigns and functions of the module", checkUnread, name, strings.Join(unpinnable, ", "))
			continue
		}
		if maps.Equal(now, table.DepsReads[name]) {
			continue
		}
		report.Absence(pass, 0, "%s: %s: Census.DepsReads pins the code beneath main's implementation of it that reads rows as %s, and it now "+
			"hashes to %s: read that code again against the entry's reason in Census.DepsFields, and each reason that leans on it, then pin it",
			checkUnread, name, pinsText(table.DepsReads[name]), pinsText(now))
	}
}

func programReads(roots []*program.Func, held map[*program.Func][]*program.Func, code *builtCode) map[string]string {
	callers := map[*program.Func][]*program.Func{}
	reached := map[*program.Func]bool{}
	queue := slices.Clone(roots)
	var reading []*program.Func
	for len(queue) > 0 {
		fn := queue[0]
		queue = queue[1:]
		if fn == nil || reached[fn] || strings.HasSuffix(fn.Package.Name, "test") {
			continue
		}
		reached[fn] = true
		if slices.ContainsFunc(fn.Function.Census, func(site program.CensusSite) bool {
			return site.Kind == program.ReadsRows && slices.Contains(readReceivers, fn.Package.Strings[site.Name])
		}) {
			reading = append(reading, fn)
		}
		var next []*program.Func
		for _, c := range fn.Calls {
			if !outsideInterfaceCall(c) {
				next = append(next, slices.Collect(c.Targets())...)
			}
			for _, hook := range c.Hooks {
				next = append(next, hook.Funcs...)
			}
		}
		next = append(next, held[fn]...)
		for _, callee := range next {
			callers[callee] = append(callers[callee], fn)
			queue = append(queue, callee)
		}
	}
	reads := map[*program.Func]bool{}
	for len(reading) > 0 {
		fn := reading[0]
		reading = reading[1:]
		if reads[fn] {
			continue
		}
		reads[fn] = true
		reading = append(reading, callers[fn]...)
	}
	pins := map[string]string{}
	for fn := range reads {
		for fn.Function.Name == "" && fn.Declaring != nil {
			fn = fn.Declaring
		}
		if fn.Function.Name != "" {
			name := fn.Package.Path + "." + fn.Function.Name
			var hash string
			switch text := code.funcs[name]; {
			case databaseMethod(name):
				hash = code.declaredCode(name)
			case text != nil && (len(text.Built) > 0 || len(text.Sent) > 0 || len(text.PinSent) > 0):
				hash = code.functionCode(name)
			default:
				hash = code.sendingCode(name)
			}
			pins[censusName(fn)] = hash
		}
	}
	return pins
}

func databaseMethod(name string) bool {
	cut := strings.LastIndex(name, ".")
	isMethod := strings.Count(shortName(name), ".") == 2
	return isMethod && (slices.Contains(statementMethods, name[cut+1:]) || slices.Contains(readReceivers, name[:cut]))
}

func pinsText(pins map[string]string) string {
	if len(pins) == 0 {
		return "none"
	}
	var held []string
	for _, name := range slices.Sorted(maps.Keys(pins)) {
		held = append(held, name+" "+pins[name])
	}
	return strings.Join(held, ", ")
}

func depsFieldKeys(prog *program.Program, name string) []string {
	pkgName, rest, _ := strings.Cut(name, ".")
	var keys []string
	for _, pkg := range prog.Packages {
		if pkg.Name != pkgName {
			continue
		}
		keys = append(keys, pkg.Path+"."+rest)
		if field, deps := strings.CutPrefix(rest, depsType+"."); deps && pkg.Path == apiPath {
			keys = append(keys, pkg.Path+"."+depsInputType+"."+field)
		}
	}
	return keys
}

func mainStoresHash(fset *token.FileSet, decls []*ast.FuncDecl) string {
	if len(decls) == 0 {
		return ""
	}
	slices.SortFunc(decls, func(x, y *ast.FuncDecl) int { return strings.Compare(funcDeclName(x), funcDeclName(y)) })
	var text bytes.Buffer
	for _, decl := range decls {
		text.WriteString(funcDeclName(decl) + "\n")
		_ = printer.Fprint(&text, fset, decl)
		text.WriteString("\n")
	}
	sum := sha256.Sum256(text.Bytes())
	return hex.EncodeToString(sum[:])[:16]
}

func mainStoresCode(pass *analysis.Pass, code *builtCode, decls []*ast.FuncDecl) string {
	var names []string
	for _, decl := range decls {
		fn, _ := pass.TypesInfo.Defs[decl.Name].(*types.Func)
		var sig *types.Signature
		if fn != nil {
			sig = fn.Signature()
		}
		names = append(names, program.NamedDeclarations(pass.TypesInfo, decl.Body, sig)...)
	}
	slices.Sort(names)
	own := code.withNames("main", mainStoresHash(pass.Fset, decls), slices.Compact(names))
	if own == "" {
		return ""
	}
	lines := map[string]bool{"main " + own: true}
	for _, decl := range decls {
		if fn, ok := pass.TypesInfo.Defs[decl.Name].(*types.Func); ok {
			if text := code.funcs[program.TextName(fn)]; text != nil && !code.statementCode(text, lines) {
				return ""
			}
		}
	}
	if len(lines) == 1 {
		return own
	}
	return linesHash(lines)
}

func mainStoresNames(decls map[*ast.FuncDecl]bool) string {
	var names []string
	for decl := range decls {
		names = append(names, funcDeclName(decl))
	}
	if len(names) == 0 {
		return "none"
	}
	slices.Sort(names)
	return strings.Join(names, ", ")
}

func funcDeclName(decl *ast.FuncDecl) string {
	if decl.Recv == nil || len(decl.Recv.List) == 0 {
		return decl.Name.Name
	}
	return types.ExprString(decl.Recv.List[0].Type) + "." + decl.Name.Name
}

func servedFollows(pass *analysis.Pass, prog *program.Program, served, api map[string]bool, table *routes.Table, census servedTables) {
	others := func(yield func(*program.Package) bool) {
		for _, pkg := range prog.Packages {
			if served[pkg.Path] && !api[pkg.Path] && !yield(pkg) {
				return
			}
		}
	}
	var apiPackages []*program.Package
	for _, pkg := range prog.Packages {
		if api[pkg.Path] {
			apiPackages = append(apiPackages, pkg)
		}
	}
	held := map[*program.Func][]*program.Func{}
	for _, fn := range prog.Functions {
		if fn.Within != nil {
			held[fn.Within] = append(held[fn.Within], fn)
		}
	}
	var walked []*program.Func
	for fn := range apiReach(prog, walkRoots(prog, table), held) {
		if api[fn.Package.Path] {
			walked = append(walked, fn)
		}
	}
	values := newInterfaceValues(apiPackages)
	followed := map[string]bool{}
	for _, fn := range walked {
		for _, c := range fn.Function.Calls {
			if c.Names.Interface > 0 && c.Names.Interface <= len(fn.Package.Interfaces) {
				if key := fn.Package.Interfaces[c.Names.Interface-1].Key; !values.outside(key) {
					followed[key] = true
				}
			}
		}
	}
	for changed := true; changed; {
		changed = false
		for pkg := range others {
			for _, each := range pkg.Conversions {
				if from := pkg.Strings[each.From]; each.Via && followed[pkg.Strings[each.Interface]] && !followed[from] {
					followed[from], changed = true, true
				}
			}
		}
	}
	for pkg := range others {
		for _, each := range pkg.Conversions {
			to, from := pkg.Strings[each.Interface], pkg.Strings[each.From]
			if !followed[to] || each.Via || !each.Outside && api[packageOf(strings.TrimPrefix(from, "*"))] || !keptMethods(prog, each, from, to, held, census) {
				continue
			}
			report.Absence(pass, 0, "%s: %s: it converts %s to %s, whose calls package api's pass follows into the types of its own program alone: "+
				"convert it in a package of that program, or leave the interface's calls unread", checkRule, strings.TrimPrefix(pkg.Path, report.ModulePath+"/"),
				strings.TrimPrefix(from, report.ModulePath+"/"), strings.TrimPrefix(to, report.ModulePath+"/"))
		}
	}
	read := walkedKeys(prog, walked, api)
	stores := map[string]bool{}
	writers := keyWriters(prog, apiPackages, api, read, held)
	for _, pkg := range apiPackages {
		for _, store := range pkg.Stores {
			if key := pkg.Strings[store.Var]; read[key] {
				stores[key] = true
			}
		}
	}
	for pkg := range others {
		for _, store := range pkg.Stores {
			key := pkg.Strings[store.Var]
			if _, wired := census.DepsFields[fieldName(prog, key)]; wired || !stores[key] || len(store.Params)+len(store.Results)+len(store.Copies) == 0 && !store.Open && !keptValues(prog, pkg, store.Values) {
				continue
			}
			report.Absence(pass, 0, "%s: %s: it writes %s, whose func values package api's pass follows through the writes of its own program alone: "+
				"write it in a package of that program, or leave its calls unread", checkRule, strings.TrimPrefix(pkg.Path, report.ModulePath+"/"), strings.TrimPrefix(key, report.ModulePath+"/"))
		}
	}
	arguments := setterArguments{prog: prog}
	for _, fn := range prog.Functions {
		if !served[fn.Package.Path] || api[fn.Package.Path] {
			continue
		}
		for _, c := range fn.Calls {
			for callee := range c.Runs() {
				for _, each := range writers[callee] {
					if each.param >= 0 && !arguments.kept(fn, c.Call, callee, each.param, map[setterParam]bool{}) {
						continue
					}
					program.Report(pass, c.Site(), "%s: %s: it calls %s, which writes %s, whose func values package api's pass follows at the calls of its own program alone: "+
						"call it from a package of that program, or leave its calls unread", checkRule, censusName(fn), censusName(callee), strings.TrimPrefix(each.key, report.ModulePath+"/"))
				}
			}
		}
	}
}

type setter struct {
	key   string
	param int
}

func keyWriters(prog *program.Program, pkgs []*program.Package, api, read map[string]bool, held map[*program.Func][]*program.Func) map[*program.Func][]setter {
	writers := map[*program.Func][]setter{}
	add := func(fn *program.Func, each setter) bool {
		if slices.Contains(writers[fn], each) {
			return false
		}
		writers[fn] = append(writers[fn], each)
		return true
	}
	for _, pkg := range pkgs {
		for _, store := range pkg.Stores {
			key := pkg.Strings[store.Var]
			if !read[key] {
				continue
			}
			for _, each := range store.Params {
				if fn := prog.Function(pkg, each.Func); fn != nil {
					add(fn, setter{key: key, param: each.Param})
				}
			}
			for _, value := range store.Values {
				if fn := prog.Function(pkg, value.Func); fn != nil && fn.Function.Name == "" && fn.Declaring != nil && runsCaptured(fn, held) {
					add(fn.Declaring, setter{key: key, param: -1})
				}
			}
		}
	}
	writes := func(callee *program.Func, param int) []string {
		var keys []string
		for _, each := range writers[callee] {
			if each.param < 0 || each.param == param || callee.Function.Variadic > 0 && each.param == callee.Function.Variadic-1 && param >= each.param {
				keys = append(keys, each.key)
			}
		}
		return keys
	}
	for changed := true; changed; {
		changed = false
		for _, fn := range prog.Functions {
			if api[fn.Package.Path] {
				for _, use := range fn.Function.Uses {
					for _, hand := range use.Hands {
						for callee := range fn.Calls[hand.Call].Runs() {
							for _, key := range writes(callee, hand.Arg) {
								changed = add(fn, setter{key: key, param: use.Param}) || changed
							}
						}
					}
				}
			}
			for _, c := range fn.Calls {
				for _, argument := range c.Call.Funcs {
					for _, from := range argument.From {
						if api[fn.Package.Path] && (from.Kind == program.ReadVariadic || from.Kind == program.ReadCapture || from.Kind == program.ReadEither || from.Kind == program.ReadUnread) {
							eachVariadicSetter(prog, fn, from, func(frame *program.Func, param int) {
								for callee := range c.Runs() {
									for _, key := range writes(callee, argument.Index) {
										changed = add(frame, setter{key: key, param: param}) || changed
									}
								}
							})
						}
						literal := prog.Function(fn.Package, from.Value)
						if !api[fn.Package.Path] || from.Kind != program.ReadFunc || literal == nil || literal.Function.Name != "" || literal.Declaring != fn || !runsCaptured(literal, held) {
							continue
						}
						for callee := range c.Runs() {
							for _, key := range writes(callee, argument.Index) {
								changed = add(fn, setter{key: key, param: -1}) || changed
							}
						}
					}
				}
			}
		}
	}
	return writers
}

func eachVariadicSetter(prog *program.Program, frame *program.Func, from program.Read, yield func(*program.Func, int)) {
	switch from.Kind {
	case program.ReadParam:
		yield(frame, from.Value)
		return
	case program.ReadVariadic:
		if frame.Function.Variadic > 0 && from.Value == frame.Function.Variadic-1 {
			yield(frame, from.Value)
			return
		}
	case program.ReadNil, program.ReadInert, program.ReadFunc:
		return
	case program.ReadEither:
		for _, origin := range from.Of {
			eachVariadicSetter(prog, frame, origin, yield)
		}
		return
	case program.ReadCapture:
		if captured := prog.Function(frame.Package, from.Value); captured != nil && len(from.Of) > 0 {
			for _, origin := range from.Of {
				eachVariadicSetter(prog, captured, origin, yield)
			}
			return
		}
	}
	for frame.Function.Name == "" && frame.Within != nil {
		frame = frame.Within
	}
	yield(frame, -1)
}

func walkRoots(prog *program.Program, table *routes.Table) []*program.Func {
	var roots []*program.Func
	unread := func(d routes.Declaration) bool {
		return d.Unknown(routes.FieldMethod) || d.Unknown(routes.FieldPattern) || d.Unknown(routes.FieldHandler)
	}
	if table == nil || table.JudgeUnread || table.BoundUnread || slices.ContainsFunc(table.Declarations, unread) {
		for _, fn := range prog.Functions {
			if fn.Package.Path == apiPath {
				roots = append(roots, fn)
			}
		}
		return roots
	}
	add := func(fn *program.Func) {
		if fn != nil {
			roots = append(roots, fn)
		}
	}
	for _, route := range table.Routes() {
		if route.Method != http.MethodGet || slices.Contains(table.Bound, route.Name()) {
			add(prog.Handler(route.Declaration))
		}
	}
	add(prog.Func(apiPath, strings.TrimPrefix(routeLayersName, "api.")))
	add(prog.Func(apiPath, strings.TrimPrefix(judgeStepName, "api.")))
	for _, judge := range table.Judges {
		add(prog.FullFunc(judge))
	}
	return roots
}

func keptMethods(prog *program.Program, conversion program.Conversion, from, to string, held map[*program.Func][]*program.Func, census servedTables) bool {
	if conversion.Promoted {
		return true
	}
	named, generic := strings.TrimPrefix(from, "*"), false
	if index := strings.IndexByte(named, '['); index >= 0 {
		named, generic = named[:index], true
	}
	if strings.ContainsAny(named, "{( ") || !strings.Contains(named, ".") {
		return true
	}
	dot := strings.LastIndex(named, ".")
	path, name := named[:dot], named[dot+1:]
	if !report.InModule(path) {
		return false
	}
	pkg := prog.Package(path)
	methods := interfaceMethodsOf(prog, to)
	if pkg == nil || methods == nil || generic {
		return true
	}
	for _, each := range pkg.Types {
		if each.Name != name || !runsMethodOf(pkg, each, methods) {
			continue
		}
		return slices.ContainsFunc(each.Methods, func(method program.Method) bool {
			sig, ok := methods[method.ID]
			fn := prog.Function(pkg, method.Func)
			return ok && sig == pkg.Strings[method.Sig] && fn != nil && !paramsAlone(prog, fn, held, census)
		})
	}
	return false
}

func paramsAlone(prog *program.Program, method *program.Func, held map[*program.Func][]*program.Func, census servedTables) bool {
	var fromParams func(frame *program.Func, reads []program.Read) bool
	fromParams = func(frame *program.Func, reads []program.Read) bool {
		for _, read := range reads {
			switch read.Kind {
			case program.ReadParam:
				if frame != method || read.Value < 0 {
					return false
				}
			case program.ReadCapture:
				declaring := prog.Function(frame.Package, read.Value)
				if declaring == nil || !fromParams(declaring, read.Of) {
					return false
				}
			default:
				return false
			}
		}
		return len(reads) > 0
	}
	var handed func(frame *program.Func, reads []program.Read) bool
	handed = func(frame *program.Func, reads []program.Read) bool {
		for _, read := range reads {
			switch read.Kind {
			case program.ReadNil, program.ReadOutside:
			case program.ReadParam, program.ReadParamCall:
				if frame != method || read.Value < 0 {
					return false
				}
			case program.ReadFuncCall:
				if !fromParams(frame, read.Of) {
					return false
				}
			case program.ReadEither:
				if !handed(frame, read.Of) {
					return false
				}
			default:
				return false
			}
		}
		return true
	}
	var alone func(fn *program.Func) bool
	alone = func(fn *program.Func) bool {
		body, pkg := fn.Function, fn.Package
		if len(body.Statements)+len(body.Pools)+len(body.Interfaces)+len(body.StoreWrites)+len(body.RuntimeWrites)+len(body.Assigns)+
			len(body.RawQueries)+len(body.Builds)+len(body.Projections) > 0 {
			return false
		}
		own := func(value program.Value) bool {
			switch {
			case value.Interface > 0:
				return false
			case value.Func > 0:
				called := prog.Function(pkg, value.Func)
				return called != nil && slices.Contains(held[fn], called)
			case value.Func < 0:
				return !report.InModule(pkg.Refs[-value.Func-1].Path)
			}
			return true
		}
		for _, c := range body.Calls {
			passesOther := slices.ContainsFunc(c.Passed, func(value program.Value) bool { return !own(value) })
			if !own(c.Names) || passesOther || c.Names == (program.Value{}) && !fromParams(fn, c.Through) {
				return false
			}
		}
		for _, call := range body.Outside {
			if call.Via > 0 || !admitted(census, outsideIn(pkg, call)) {
				return false
			}
		}
		if len(body.FuncReturns) > 0 || slices.ContainsFunc(body.Returns, func(returned program.Returned) bool { return !handed(fn, returned.From) }) {
			return false
		}
		return !slices.ContainsFunc(held[fn], func(literal *program.Func) bool { return !alone(literal) })
	}
	return alone(method)
}

func admitted(census servedTables, call outsideCall) bool {
	if standardLibrary(call.path) && slices.ContainsFunc(call.keys(), func(key string) bool { _, named := census.ResultOnly[key]; return named }) {
		return true
	}
	_, third := census.ThirdParty[call.String()]
	_, read := census.OutboundReads[call.String()]
	return third || read
}

func fieldName(prog *program.Program, key string) string {
	for _, pkg := range prog.Packages {
		if rest, ok := strings.CutPrefix(key, pkg.Path+"."); ok && !strings.Contains(rest, "/") {
			return pkg.Name + "." + rest
		}
	}
	return key
}

func interfaceMethodsOf(prog *program.Program, key string) map[string]string {
	for _, pkg := range prog.Packages {
		for _, each := range pkg.Interfaces {
			if each.Key == key {
				methods := map[string]string{}
				for _, method := range each.Methods {
					methods[method.ID] = pkg.Strings[method.Sig]
				}
				return methods
			}
		}
	}
	return nil
}

func keptValues(prog *program.Program, pkg *program.Package, values []program.Value) bool {
	return slices.ContainsFunc(values, func(value program.Value) bool {
		return value.Interface > 0 || prog.Function(pkg, value.Func) != nil
	})
}

type setterParam struct {
	fn    *program.Func
	param int
}

type setterArguments struct {
	prog    *program.Program
	callers map[*program.Func][]*program.CallSite
	taken   map[string]bool
}

func (a *setterArguments) kept(fn *program.Func, c *program.Call, callee *program.Func, param int, seen map[setterParam]bool) bool {
	if c.TupleArgs {
		return true
	}
	variadic := callee.Function.Variadic > 0 && param == callee.Function.Variadic-1
	if variadic && c.Arity <= param {
		return false
	}
	found := false
	for _, arg := range c.Funcs {
		if arg.Index != param && (!variadic || arg.Index < param) {
			continue
		}
		found = true
		for _, read := range arg.From {
			if a.from(fn, read, seen) {
				return true
			}
		}
	}
	return !found
}

func (a *setterArguments) from(fn *program.Func, read program.Read, seen map[setterParam]bool) bool {
	switch read.Kind {
	case program.ReadNil, program.ReadInert:
		return false
	case program.ReadEither:
		return slices.ContainsFunc(read.Of, func(each program.Read) bool { return a.from(fn, each, seen) })
	case program.ReadCapture:
		frame := a.prog.Function(fn.Package, read.Value)
		return frame == nil || slices.ContainsFunc(read.Of, func(each program.Read) bool { return a.from(frame, each, seen) })
	case program.ReadParam, program.ReadVariadic:
		return a.parameter(fn, read.Value, seen)
	case program.ReadOutside:
		return len(read.Of) > 0
	case program.ReadFunc:
		return read.Interface > 0 || a.prog.Function(fn.Package, read.Value) != nil
	}
	return true
}

func (a *setterArguments) parameter(fn *program.Func, param int, seen map[setterParam]bool) bool {
	key := setterParam{fn: fn, param: param}
	if a.taken == nil {
		a.taken = map[string]bool{}
		for _, pkg := range a.prog.Packages {
			for _, name := range pkg.Taken {
				a.taken[name] = true
			}
		}
	}
	if seen[key] || fn.Function.Name == "" || a.taken[fn.Package.Path+"."+fn.Function.Name] {
		return true
	}
	seen[key] = true
	defer delete(seen, key)
	if a.callers == nil {
		a.callers = map[*program.Func][]*program.CallSite{}
		for _, caller := range a.prog.Functions {
			for _, call := range caller.Calls {
				for callee := range call.Runs() {
					a.callers[callee] = append(a.callers[callee], call)
				}
			}
		}
	}
	callers := a.callers[fn]
	return len(callers) == 0 || slices.ContainsFunc(callers, func(call *program.CallSite) bool {
		return a.kept(call.Func, call.Call, fn, param, seen)
	})
}

func runsCaptured(literal *program.Func, held map[*program.Func][]*program.Func) bool {
	var fromCaller func(reads []program.Read, captured bool) bool
	fromCaller = func(reads []program.Read, captured bool) bool {
		for _, read := range reads {
			within := captured
			switch read.Kind {
			case program.ReadUnread:
				return true
			case program.ReadCapture:
				within = true
			case program.ReadFunc, program.ReadNil, program.ReadInert, program.ReadOutside, program.ReadArgument, program.ReadStored, program.ReadEither:
			default:
				if captured {
					return true
				}
			}
			if fromCaller(read.Of, within) {
				return true
			}
		}
		return false
	}
	for _, c := range literal.Function.Calls {
		if fromCaller(c.Through, false) || slices.ContainsFunc(c.Funcs, func(argument program.ArgFrom) bool { return fromCaller(argument.From, false) }) {
			return true
		}
	}
	return slices.ContainsFunc(held[literal], func(fn *program.Func) bool { return runsCaptured(fn, held) })
}

func apiReach(prog *program.Program, roots []*program.Func, held map[*program.Func][]*program.Func) map[*program.Func]bool {
	reached := map[*program.Func]bool{}
	var queue []*program.Func
	add := func(fn *program.Func) {
		if fn != nil && !reached[fn] {
			reached[fn] = true
			queue = append(queue, fn)
		}
	}
	for _, fn := range roots {
		add(fn)
	}
	for len(queue) > 0 {
		fn := queue[0]
		queue = queue[1:]
		for _, c := range fn.Calls {
			for target := range c.Targets() {
				add(target)
			}
			for _, handed := range c.Handed {
				add(handed)
			}
		}
		for _, literal := range held[fn] {
			add(literal)
		}
	}
	return reached
}

func walkedKeys(prog *program.Program, walked []*program.Func, api map[string]bool) map[string]bool {
	keys := map[string]bool{}
	var queue []string
	var collect func(pkg *program.Package, reads []program.Read)
	collect = func(pkg *program.Package, reads []program.Read) {
		for _, each := range reads {
			if each.Kind == program.ReadStored {
				if key := pkg.Strings[each.Name]; !keys[key] {
					keys[key] = true
					queue = append(queue, key)
				}
			}
			collect(pkg, each.Of)
		}
	}
	for _, fn := range walked {
		for _, c := range fn.Function.Calls {
			collect(fn.Package, c.Through)
			for _, argument := range c.Funcs {
				collect(fn.Package, argument.From)
			}
		}
		for _, returned := range fn.Function.FuncReturns {
			collect(fn.Package, returned.From)
		}
	}
	setters := map[*program.Func][]int{}
	for len(queue) > 0 {
		key := queue[0]
		queue = queue[1:]
		for _, copied := range prog.StoredCopies(key) {
			if !keys[copied] {
				keys[copied] = true
				queue = append(queue, copied)
			}
		}
		_, params, _, _ := prog.StoredIn(key)
		for _, each := range params {
			setters[each.Func] = append(setters[each.Func], each.Param)
		}
		if len(queue) > 0 {
			continue
		}
		for _, fn := range prog.Functions {
			if !api[fn.Package.Path] {
				continue
			}
			for _, c := range fn.Calls {
				for callee := range c.Runs() {
					for _, param := range setters[callee] {
						for _, argument := range c.Call.Funcs {
							if argument.Index == param {
								collect(fn.Package, argument.From)
							}
						}
					}
				}
			}
		}
		clear(setters)
	}
	return keys
}
