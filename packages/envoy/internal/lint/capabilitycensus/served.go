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

// serverPath is the Dispatch server's main package. The packages it links are the served
// program, whose every non-test package the module-wide checks read.
const serverPath = report.ModulePath + "/cmd/dispatch"

// servedHere reports whether the module-wide checks run in pass, a pass of the server's main
// package: go vet vets a package that has test files of its own package only as its test variant,
// so they run in that variant, and in the package's own pass where it has no such file. Where the
// package's directory cannot be read they run in the package's own pass too.
func servedHere(pass *analysis.Pass) bool {
	if len(pass.Files) == 0 || slices.ContainsFunc(pass.Files, func(file *ast.File) bool { return isTestFile(pass, file) }) {
		return len(pass.Files) > 0
	}
	found, err := build.ImportDir(filepath.Dir(pass.Fset.File(pass.Files[0].Pos()).Name()), 0)
	return err != nil || len(found.TestGoFiles) == 0
}

// isTestFile reports whether file is a _test.go file of pass.
func isTestFile(pass *analysis.Pass, file *ast.File) bool {
	return strings.HasSuffix(pass.Fset.File(file.Pos()).Name(), "_test.go")
}

// servedPass holds, in the pass of the server's main package, the module-wide checks of the forms
// that carry no mapped error to the packages the server links besides package api's program,
// which the test pass of package api reads itself (sinkFaults, readOutside): no function of one
// changes a package-level variable of a package outside the module where it can hand it code of
// the module, or assigns a package-level error of the module after its declaration, and no type
// of one implements context.Context with an Err of its own unless a type of package api's program
// does too, since package api's pass reads ctx.Err by its own program alone. Package api's pass
// follows a call of an interface's method, and a func value a variable or a field holds, by its
// own program alone too (outsideInterface, storedFuncs), so no such package converts a value to an
// interface that pass follows, writes a variable or a field it follows, or calls a function whose
// parameter is written there or that declares a literal written there, where a walk of the census
// meets the interface's call or the variable's read and the value can run something a rule reads
// (servedFollows). Each package the server links, followed through the imports of the summaries,
// must load (a summary of it in the program). Each entry of Census.DepsFields pins the functions
// of main that store its field (mainStores), and each entry of Census.Implementers lists the types
// of the server's whole program that implement its interface with a method that runs something
// (servedImplementers).
func servedPass(pass *analysis.Pass, table Census) error {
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

// servedImplementers reports, in the pass of the server's main package, each entry of
// Census.Implementers whose list is not every type of the server's program (the packages it
// links, served) that implements the entry's interface with a method that runs something a rule
// reads (a method of program.Package's Types the summary keeps): a type the list misses, a type it
// names that is no such type, and an entry that names no interface the program holds.
func servedImplementers(pass *analysis.Pass, prog *program.Program, served map[string]bool, table Census) {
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

// interfaceMethods is the method set of the interface the program holds by name ("<package
// name>.<type>"), each method's Id to its signature; nil where it holds none.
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

// runsMethodOf reports whether t, a type of pkg, has every method of methods (interfaceMethods),
// and the summary keeps one of them as running something a rule reads (Method's Func).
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

// mainStores reports, in the pass of the server's main package, each entry of Census.DepsFields
// whose field main's functions store otherwise than Census.MainHashes pins: the functions of main's
// non-test files whose bodies store the field, in an assignment or a keyed literal (for a field of
// package api's Deps, DepsInput's field of its name, which main fills), or store a field the
// server's program copies into it (program.StoredCopies: routes.AppContextOptions' field, which
// routes.BuildAppContext copies into DepsInput's), hashed together (mainStoresHash).
func mainStores(pass *analysis.Pass, prog *program.Program, table Census) {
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
		if rest, ok := strings.CutPrefix(name, "api.DepsInput."); ok && variable.Pkg().Path() == apiPath {
			name = "api." + depsType + "." + rest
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
	for _, name := range slices.Sorted(maps.Keys(table.DepsFields)) {
		got := mainStoresHash(pass.Fset, slices.Collect(maps.Keys(stores[name])))
		if pinned, ok := table.MainHashes[name]; ok && pinned == got {
			continue
		}
		report.Absence(pass, 0, "%s: %s: Census.MainHashes pins main's functions that store it at %q, and they hash to %q (%s): read them again against "+
			"the entry's reason in Census.DepsFields, then pin %q", checkUnread, name, table.MainHashes[name], got, mainStoresNames(stores[name]), got)
	}
}

// depsFieldKeys is each key (program.Keyer) of the field an entry of Census.DepsFields names,
// "<package name>.<type>.<field>", in each package of the program of that name: for a field of
// package api's Deps, DepsInput's field of its name too, which main fills.
func depsFieldKeys(prog *program.Program, name string) []string {
	pkgName, rest, _ := strings.Cut(name, ".")
	var keys []string
	for _, pkg := range prog.Packages {
		if pkg.Name != pkgName {
			continue
		}
		keys = append(keys, pkg.Path+"."+rest)
		if field, deps := strings.CutPrefix(rest, depsType+"."); deps && pkg.Path == apiPath {
			keys = append(keys, pkg.Path+".DepsInput."+field)
		}
	}
	return keys
}

// mainStoresHash is the hash of decls, functions of main, by their names and their text in sorted
// order: its first 16 hex digits of SHA-256, "" for none.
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

// mainStoresNames names the functions of decls, sorted, "none" for none.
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

// funcDeclName is decl's name, "Recv.Name" for a method.
func funcDeclName(decl *ast.FuncDecl) string {
	if decl.Recv == nil || len(decl.Recv.List) == 0 {
		return decl.Name.Name
	}
	return types.ExprString(decl.Recv.List[0].Type) + "." + decl.Name.Name
}

// servedFollows reports, in the pass of the server's main package, each package the server links
// besides package api's program that converts a value to an interface whose calls package api's
// pass follows into the types of its own program, writes a variable or a field that program
// writes and reads, or calls a function of that program that writes a parameter there, declares a
// literal written there, or hands a parameter or such a literal on to a function that does
// (servedPass, keyWriters). A call or a read counts where a function of package api's program that a
// walk of the census reaches makes it (walkRoots, apiReach). A conversion of a type that runs
// nothing a rule reads through the interface (keptMethods), a write of functions the summary keeps
// none of, a setter's call that passes such functions alone (keptValues, keptArgument), and a call
// of a function whose literal runs no func value it captures from the call (runsCaptured) do not
// count: the walk would enter nothing there that its own program does not hold. Nor does a write
// of a field Census.DepsFields names, whose writes in main Census.MainHashes pins (mainStores). A
// function of that program that no run of it reaches, whose parameters package api's pass reads as
// holding nothing (neverRuns), is checked so too: what main hands it lives past its call only where
// it lands in a variable or a field a walk reads.
func servedFollows(pass *analysis.Pass, prog *program.Program, served, api map[string]bool, table *routes.Table, census Census) {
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
	for _, fn := range prog.Functions {
		if !served[fn.Package.Path] || api[fn.Package.Path] {
			continue
		}
		for _, c := range fn.Calls {
			for callee := range c.Runs() {
				for _, each := range writers[callee] {
					if each.param >= 0 && !keptArgument(prog, fn.Package, c.Call, each.param) {
						continue
					}
					program.Report(pass, c.Site(), "%s: %s: it calls %s, which writes %s, whose func values package api's pass follows at the calls of its own program alone: "+
						"call it from a package of that program, or leave its calls unread", checkRule, censusName(fn), censusName(callee), strings.TrimPrefix(each.key, report.ModulePath+"/"))
				}
			}
		}
	}
}

// setter is a variable or a field key a function writes what a call of it hands parameter param,
// -1 for any parameter (a literal it declares that runs a func value it captures).
type setter struct {
	key   string
	param int
}

// keyWriters is, for each function of pkgs, package api's program, each variable or field of read,
// the keys a walk reads, that a call of it can write a func value it is handed into: a parameter
// its body writes there (program.Store.Params), a literal it declares written there that runs a
// func value it captures (runsCaptured), and, until nothing changes, a parameter it hands on to a
// setter's parameter (program.ParameterUse.Hands) and such a literal it hands to one.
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
			if each.param < 0 || each.param == param {
				keys = append(keys, each.key)
			}
		}
		return keys
	}
	for changed := true; changed; {
		changed = false
		for _, fn := range prog.Functions {
			if !api[fn.Package.Path] {
				continue
			}
			for _, use := range fn.Function.Uses {
				for _, hand := range use.Hands {
					for callee := range fn.Calls[hand.Call].Runs() {
						for _, key := range writes(callee, hand.Arg) {
							changed = add(fn, setter{key: key, param: use.Param}) || changed
						}
					}
				}
			}
			for _, c := range fn.Calls {
				for _, argument := range c.Call.Funcs {
					for _, from := range argument.From {
						literal := prog.Function(fn.Package, from.Value)
						if from.Kind != program.ReadFunc || literal == nil || literal.Function.Name != "" || literal.Declaring != fn || !runsCaptured(literal, held) {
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

// walkRoots is where the census's walks start in the server's program: the handler of each route
// of api's table but a GET no row of goingToolRoutesV2 binds, which no walk of the census runs
// (checker.rows), routeLayers and judgeStep, whose calls through a layer's fields run the table's
// rows, and each judge and read of a body's targets a declareCapabilityJudge call names
// (routes.ReadJudges); every function of package api where the program holds no table, or the
// table holds a route, a declareCapabilityJudge call or goingToolRoutesV2 the reader cannot read
// whole.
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

// keptMethods reports whether from, a type a package converts to the interface to (conversion,
// by its keys), can run something a rule reads through a method of to: a named type of the module
// one of whose methods of to the summary keeps (runsMethodOf), but for one that runs only what it
// is handed (paramsAlone), a generic one, one an embedded interface answers a method of to for
// (program.Conversion's Promoted), and a value of an interface or of an unnamed type, whose
// dynamic type the census cannot name. A named type of the module none of whose methods the
// summary keeps (program.Package's Types holds none of it), and a named type outside the module,
// run nothing the census reads.
func keptMethods(prog *program.Program, conversion program.Conversion, from, to string, held map[*program.Func][]*program.Func, census Census) bool {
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

// paramsAlone reports whether method, a method the summary keeps, runs only what its caller hands
// it, read from its body and the literals that body holds (held): each call runs a parameter of
// the method, itself or as a literal captures it, or a literal the body holds, and names no
// function of the module nor a method of an interface; each call outside the module is made in
// the body itself and is one the census table names as computing only its result or as a read
// (Census.ResultOnly, Census.ThirdParty, Census.OutboundReads); each error or code it returns is
// nil, a parameter, or what such a call answers; and the body sends no statement, writes no store
// and assigns no package-level variable. Such a method runs nothing a rule reads that the walk does
// not meet at the call that hands it its parameters.
func paramsAlone(prog *program.Program, method *program.Func, held map[*program.Func][]*program.Func, census Census) bool {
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
		// own reports whether value, what a call names or passes, is one of fn's literals or a
		// function outside the module, whose calls body.Outside judges.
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

// admitted reports whether the census table names call, a call outside the module, as computing
// only its result (Census.ResultOnly, the standard library's) or as a read (Census.ThirdParty,
// Census.OutboundReads).
func admitted(census Census, call outsideCall) bool {
	if standardLibrary(call.path) && slices.ContainsFunc(call.keys(), func(key string) bool { _, named := census.ResultOnly[key]; return named }) {
		return true
	}
	_, third := census.ThirdParty[call.String()]
	_, read := census.OutboundReads[call.String()]
	return third || read
}

// fieldName is key, a variable's or a field's key ("<package path>.<name>"), as the census names
// it: by its package's name.
func fieldName(prog *program.Program, key string) string {
	for _, pkg := range prog.Packages {
		if rest, ok := strings.CutPrefix(key, pkg.Path+"."); ok && !strings.Contains(rest, "/") {
			return pkg.Name + "." + rest
		}
	}
	return key
}

// interfaceMethodsOf is interfaceMethods by the interface's key ("<package path>.<type>").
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

// keptValues reports whether a function of values, func values pkg writes into a variable or a
// field (program.Store's Values), is one the summary keeps, or an interface's method: one that
// can run something a rule reads.
func keptValues(prog *program.Program, pkg *program.Package, values []program.Value) bool {
	return slices.ContainsFunc(values, func(value program.Value) bool {
		return value.Interface > 0 || prog.Function(pkg, value.Func) != nil
	})
}

// keptArgument reports whether c, a call of pkg's, can pass its argument param a function that
// runs something a rule reads: one the summary keeps, an interface's method value, the result of
// a call outside the module given an argument that can run code of the module, or any value but
// nil, a function the summary keeps none of and such a result given none (program.Call.Funcs).
func keptArgument(prog *program.Program, pkg *program.Package, c *program.Call, param int) bool {
	at := slices.IndexFunc(c.Funcs, func(each program.ArgFrom) bool { return each.Index == param })
	if at < 0 {
		return true
	}
	return slices.ContainsFunc(c.Funcs[at].From, func(read program.Read) bool {
		switch read.Kind {
		case program.ReadNil, program.ReadInert:
			return false
		case program.ReadOutside:
			return len(read.Of) > 0
		case program.ReadFunc:
			return read.Interface > 0 || prog.Function(pkg, read.Value) != nil
		}
		return true
	})
}

// runsCaptured reports whether literal, a function literal written into a variable or a field, or
// a literal it holds (held), calls or passes on a func value it captures (program.ReadCapture)
// that can be more than a function the program names, nil or inert: a value its declaring
// function was handed, the result of a call, or one the census cannot read. Only such a value
// can come from what a call of the declaring function passes, so only then does a caller outside
// package api's program change what the literal runs.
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

// apiReach is each function of the server's program the walks reach from roots: what each call of
// a reached function can run (CallSite.Targets and Handed, which in the server's program hold
// every type and every store it links), and each literal a reached function holds (held), which
// only a run of that function makes.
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

// walkedKeys is each variable or field whose func values a walk of package api's pass can read:
// those walked, functions of package api's program a walk can reach, read through, pass on or
// return (program.ReadStored among their reads), each one a variable or a field it reads copies
// (program.StoredCopies), and each one a call of a function of that program passes to a setter
// whose parameter is stored in one of them, which the walk follows to the setter's callers.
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
