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
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// serverPath is the Dispatch server's main package. The packages it links are the served
// program, whose every non-test package the module-wide checks read.
const serverPath = report.ModulePath + "/cmd/dispatch"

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
// parameter is written there or that declares a literal written there (servedFollows). Each
// package the server links, followed through the imports of the summaries, must load (a summary of
// it in the program). Each entry of Census.DepsFields pins the functions of main that store its
// field (mainStores), and each entry of Census.Implementers lists the types of the server's whole
// program that implement its interface with a method that runs something (servedImplementers).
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
					"as carrying no error a writer maps only while the module keeps none of its state there", checkRule, fn.Name, short)
			case sentinels[name]:
				program.Report(pass, site, "%s: %s: it assigns %s, a package-level error of the module, after its declaration: the census follows a sentinel "+
					"as the error it was declared with only while no function assigns it", checkRule, fn.Name, short)
			}
		}
	}
	servedFollows(pass, prog, served, api)
	mainStores(pass, table)
	servedImplementers(pass, prog, table)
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
// Census.Implementers whose list is not every type of the server's program that implements the
// entry's interface with a method that runs something a rule reads (a method of program.Package's
// Types the summary keeps): a type the list misses, a type it names that is no such type, and an
// entry that names no interface the program holds.
func servedImplementers(pass *analysis.Pass, prog *program.Program, table Census) {
	for _, name := range slices.Sorted(maps.Keys(table.Implementers)) {
		methods := interfaceMethods(prog, name)
		if methods == nil {
			report.Absence(pass, 0, "%s: %s: Census.Implementers names it, and the server's program holds no interface of that name: take the entry off, or "+
				"point it at the interface", checkUnread, name)
			continue
		}
		var got []string
		for _, pkg := range prog.Packages {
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
// whose field main's functions store otherwise than Census.MainHashes pins: the functions of main
// whose bodies store the field, in an assignment or a keyed literal (for a field of package api's
// Deps, DepsInput's field of its name, which main fills), hashed together (mainStoresHash).
func mainStores(pass *analysis.Pass, table Census) {
	keyer := program.NewKeyer()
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
		if _, named := table.DepsFields[name]; !named {
			return
		}
		if stores[name] == nil {
			stores[name] = map[*ast.FuncDecl]bool{}
		}
		stores[name][decl] = true
	}
	for _, file := range pass.Files {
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
// writes, or calls a function of that program that writes a parameter there or declares a literal
// written there (servedPass).
func servedFollows(pass *analysis.Pass, prog *program.Program, served, api map[string]bool) {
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
	values := newInterfaceValues(apiPackages)
	followed := map[string]bool{}
	for _, pkg := range apiPackages {
		for _, fn := range pkg.Functions {
			for _, c := range fn.Calls {
				if c.Names.Interface > 0 && c.Names.Interface <= len(pkg.Interfaces) {
					if key := pkg.Interfaces[c.Names.Interface-1].Key; !values.outside(key) {
						followed[key] = true
					}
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
			if !followed[to] || each.Via || !each.Outside && api[packageOf(strings.TrimPrefix(from, "*"))] {
				continue
			}
			report.Absence(pass, 0, "%s: %s: it converts %s to %s, whose calls package api's pass follows into the types of its own program alone: "+
				"convert it in a package of that program, or leave the interface's calls unread", checkRule, strings.TrimPrefix(pkg.Path, report.ModulePath+"/"),
				strings.TrimPrefix(from, report.ModulePath+"/"), strings.TrimPrefix(to, report.ModulePath+"/"))
		}
	}
	stores := map[string]bool{}
	writers := map[*program.Func]string{}
	for _, pkg := range apiPackages {
		for _, store := range pkg.Stores {
			key := pkg.Strings[store.Var]
			stores[key] = true
			for _, each := range store.Params {
				if fn := prog.Function(pkg, each.Func); fn != nil {
					writers[fn] = key
				}
			}
			for _, value := range store.Values {
				if fn := prog.Function(pkg, value.Func); fn != nil && fn.Function.Name == "" && fn.Declaring != nil {
					writers[fn.Declaring] = key
				}
			}
		}
	}
	for pkg := range others {
		for _, store := range pkg.Stores {
			if key := pkg.Strings[store.Var]; stores[key] {
				report.Absence(pass, 0, "%s: %s: it writes %s, whose func values package api's pass follows through the writes of its own program alone: "+
					"write it in a package of that program, or leave its calls unread", checkRule, strings.TrimPrefix(pkg.Path, report.ModulePath+"/"), strings.TrimPrefix(key, report.ModulePath+"/"))
			}
		}
	}
	for _, fn := range prog.Functions {
		if !served[fn.Package.Path] || api[fn.Package.Path] {
			continue
		}
		for _, c := range fn.Calls {
			for callee := range c.Runs() {
				if key, ok := writers[callee]; ok {
					program.Report(pass, c.Site(), "%s: %s: it calls %s, which writes %s, whose func values package api's pass follows at the calls of its own program alone: "+
						"call it from a package of that program, or leave its calls unread", checkRule, fn.Name, callee.Name, strings.TrimPrefix(key, report.ModulePath+"/"))
				}
			}
		}
	}
}
