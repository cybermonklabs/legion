package textcheck

//ci:reads packages/envoy/cmd/cipher/*.go !**/*_test.go TestTheAgentSecretsClientEnvironmentReadsAreListed parses this package's non-test Go files through goFiles
//ci:reads packages/envoy/internal/cipherclient/*.go !**/*_test.go TestTheAgentSecretsClientEnvironmentReadsAreListed parses this package's non-test Go files through goFiles
//ci:reads packages/envoy/internal/googleidentity/*.go !**/*_test.go TestTheAgentSecretsClientEnvironmentReadsAreListed parses this package's non-test Go files through goFiles
//ci:reads packages/envoy/internal/cipher/helper/*.go !**/*_test.go TestTheAgentSecretsClientEnvironmentReadsAreListed parses this package's non-test Go files through goFiles
//ci:reads packages/pi-legion/scripts/skill-scenarios/testdata/agent-secrets-env-reads.txt TestTheAgentSecretsClientEnvironmentReadsAreListed compares exactly the names listed in this fixture

import (
	"errors"
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const (
	agentSecretsModule          = "github.com/sjawhar/envoy"
	agentSecretsInventoryHeader = "# Checked by TestTheAgentSecretsClientEnvironmentReadsAreListed."
)

var agentSecretsSourceDirs = []string{"cmd/cipher", "internal/cipherclient", "internal/googleidentity", "internal/cipher/helper"}

func TestTheAgentSecretsClientEnvironmentReadsAreListed(t *testing.T) {
	t.Parallel()
	probe := "cmd/cipher/probe.go"
	const callProbe = `package main
import "os"
func use(...[]string) {}
`
	callException := []agentSecretsWholeEnvSite{{file: probe, function: "probe", recipient: "use", arg: 0}}
	assignmentException := []agentSecretsWholeEnvSite{{file: probe, function: "probe", variable: "environ"}}
	staleCall := probe + ": stale os.Environ exception for probe (use argument 0)"
	const unexpected = "unexpected whole-environment reader os.Environ"
	for _, row := range []struct {
		name       string
		source     string
		listed     []string
		exceptions []agentSecretsWholeEnvSite
		want       []string
	}{
		{
			name: "a new literal must be listed and a stale name removed",
			source: `package main
import env "os"
func probe() string { return env.Getenv("NEW_NAME") }
`,
			listed: []string{"OLD_NAME"},
			want:   []string{`add ["NEW_NAME"]`, `remove ["OLD_NAME"]`},
		},
		{
			name: "a constant from an imported scope package resolves",
			source: `package main
import "os"
import client "` + agentSecretsModule + `/internal/cipherclient"
func probe() string { return os.Getenv(client.SharedKey) }
`,
			listed: []string{"SHARED_NAME"},
		},
		{
			name: "a renamed getter with a dynamic argument fails",
			source: `package main
func probe(read func(key string) string, name string) string {
	return read(name)
}
`,
			want: []string{probe + ":3:", "unresolved environment name"},
		},
		{
			name: "a local variable cannot take its value from a shadowed constant",
			source: `package main
import "os"
const key = "SHADOWED_NAME"
func probe(key string) string { return os.Getenv(key) }
`,
			want: []string{probe + ":4:", "unresolved environment name"},
		},
		{
			name: "a reader handed outside scope fails",
			source: `package main
import "os"
import "reflect"
func probe() reflect.Value { return reflect.ValueOf(os.Getenv) }
`,
			want: []string{probe + ":4:", "reader passed outside scan scope"},
		},
		{
			name: "a new whole-environment read fails",
			source: `package main
import "os"
func probe() []string { return os.Environ() }
`,
			want: []string{probe + ":3:", "unexpected whole-environment reader os.Environ"},
		},
		{
			name: "lines inserted above the same call preserve the exception",
			source: callProbe + `func probe() {

	// The same call is now two lines lower.
	use(os.Environ())
}
`,
			exceptions: callException,
		},
		{
			name: "a duplicate call cannot reuse an exception",
			source: callProbe + `func probe() {
	use(os.Environ())
	use(os.Environ())
}
`,
			exceptions: callException,
			want:       []string{probe + ":6: " + unexpected},
		},
		{
			name: "a different function leaves the call exception stale",
			source: callProbe + `func other() {
	use(os.Environ())
}
`,
			exceptions: callException,
			want: []string{
				staleCall,
				probe + ":5: " + unexpected,
			},
		},
		{
			name: "a different call or argument leaves the call exception stale",
			source: callProbe + `func probe() {
	use(nil, os.Environ())
	other(os.Environ())
}
func other([]string) {}
`,
			exceptions: callException,
			want: []string{
				staleCall,
				probe + ":5: " + unexpected,
				probe + ":6: " + unexpected,
			},
		},
		{
			name: "an anonymous function cannot use its enclosing function's exception",
			source: callProbe + `func probe() {
	func() { use(os.Environ()) }()
}
`,
			exceptions: callException,
			want: []string{
				staleCall,
				probe + ":5: " + unexpected,
			},
		},
		{
			name: "a direct short variable declaration can use its exception",
			source: `package main
import "os"
func probe() []string {
	environ := os.Environ()
	return environ
}
`,
			exceptions: assignmentException,
		},
		{
			name: "a changed assignment leaves the declaration exception stale",
			source: `package main
import "os"
func probe() {
	var environ []string
	environ = os.Environ()
	snapshot := os.Environ()
	_ = snapshot
	{
		environ, other := os.Environ(), 0
		_, _ = environ, other
	}
	_ = environ
}
`,
			exceptions: assignmentException,
			want: []string{
				probe + ": stale os.Environ exception for probe (environ := os.Environ())",
				probe + ":5: " + unexpected,
				probe + ":6: " + unexpected,
				probe + ":9: " + unexpected,
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			root := t.TempDir()
			plant := func(path, text string) {
				t.Helper()
				path = filepath.Join(root, path)
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			for _, dir := range agentSecretsSourceDirs {
				if err := os.MkdirAll(filepath.Join(root, dir), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			plant(probe, row.source)
			plant("internal/cipherclient/names.go", "package cipherclient\n\nconst SharedKey = \"SHARED_\" + \"NAME\"\n")
			plant("inventory.txt", agentSecretsInventoryText(row.listed))
			err := checkAgentSecretsEnvReads(root, filepath.Join(root, "inventory.txt"), row.exceptions)
			if len(row.want) == 0 {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			for _, want := range row.want {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("want %q in inventory error, got %v", want, err)
				}
			}
		})
	}

	t.Run("client source matches the fixture", func(t *testing.T) {
		inventory := "../../../pi-legion/scripts/skill-scenarios/testdata/agent-secrets-env-reads.txt"
		if err := checkAgentSecretsEnvReads("../..", inventory, agentSecretsWholeEnvExceptions); err != nil {
			t.Fatal(err)
		}
	})
}

type agentSecretsWholeEnvSite struct {
	file, function, receiver string
	// A direct argument to recipient, or the sole value in variable's short declaration.
	recipient string
	arg       int // Zero-based.
	variable  string
}

var agentSecretsWholeEnvExceptions = []agentSecretsWholeEnvSite{
	// exec: take one snapshot of the inherited environment for the command.
	{file: "cmd/cipher/main.go", function: "cmdExec", variable: "environ"},
	// register --exec: start the requested child.
	{file: "cmd/cipher/register.go", function: "cmdRegister", recipient: "syscall.Exec", arg: 2},
	// result-grant: strip OIDC request variables.
	{file: "cmd/cipher/result_grant.go", function: "cmdResultGrant", recipient: "slices.DeleteFunc", arg: 0},
	// renew --sign-in: start the detached renewer.
	{file: "cmd/cipher/signin_renewer.go", function: "detachedRenewerCommand", recipient: "renewerCommand", arg: 1},
	// whoami and self can start the same binary's renew --sign-in.
	{file: "cmd/cipher/signin_renewer.go", function: "startRenewer", receiver: "keptSignIn", recipient: "firstStageCommand", arg: 2},
}

func (site agentSecretsWholeEnvSite) staleError() error {
	function := site.function
	if site.receiver != "" {
		function = site.receiver + "." + function
	}
	const stale = "%s: stale os.Environ exception for %s "
	const advice = "; remove it or review the moved read"
	if site.variable != "" {
		return fmt.Errorf(stale+"(%s := os.Environ())"+advice, site.file, function, site.variable)
	}
	return fmt.Errorf(stale+"(%s argument %d)"+advice, site.file, function, site.recipient, site.arg)
}

func agentSecretsInventoryText(names []string) string {
	if len(names) == 0 {
		return agentSecretsInventoryHeader + "\n"
	}
	return agentSecretsInventoryHeader + "\n" + strings.Join(names, "\n") + "\n"
}

func checkAgentSecretsEnvReads(root, inventory string, exceptions []agentSecretsWholeEnvSite) error {
	got, err := scanAgentSecretsEnvReads(root, exceptions)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(inventory)
	if err != nil {
		return err
	}
	var listed []string
	for line := range strings.SplitSeq(string(data), "\n") {
		if line != "" && !strings.HasPrefix(line, "#") {
			listed = append(listed, line)
		}
	}
	if slices.Equal(got, listed) {
		if string(data) != agentSecretsInventoryText(got) {
			return fmt.Errorf("%s: want the test comment and one name per LF-terminated line", inventory)
		}
		return nil
	}
	var add, remove []string
	for _, name := range got {
		if !slices.Contains(listed, name) {
			add = append(add, name)
		}
	}
	for _, name := range listed {
		if !slices.Contains(got, name) {
			remove = append(remove, name)
		}
	}
	if len(add) == 0 && len(remove) == 0 {
		return fmt.Errorf("%s: list each name once, in sorted order", inventory)
	}
	return fmt.Errorf("%s: names read by agent-secrets differ from the sorted inventory: add %q; remove %q", inventory, add, remove)
}

// Check bindings against the parsed source without loading dependencies or running Go commands.
// Outside imports supply package names, not declarations. The AST walk still visits expressions
// that the type checker could not check; an unbound candidate read or handoff does not pass.
func scanAgentSecretsEnvReads(root string, exceptions []agentSecretsWholeEnvSite) ([]string, error) {
	var roots []string
	for _, dir := range agentSecretsSourceDirs {
		roots = append(roots, filepath.Join(root, dir))
	}
	packages := map[string]*agentSecretsSourcePackage{}
	var files []agentSecretsSourceFile
	var fset *token.FileSet
	_, err := goFiles(roots, true, func(at string, file *ast.File, fileset *token.FileSet) {
		fset = fileset
		// goFiles can only return paths below root.
		rel, _ := filepath.Rel(filepath.Clean(root), at)
		rel = filepath.ToSlash(rel)
		importPath := agentSecretsModule + "/" + filepath.ToSlash(filepath.Dir(rel))
		pkg := packages[importPath]
		if pkg == nil {
			pkg = &agentSecretsSourcePackage{pkg: types.NewPackage(importPath, file.Name.Name)}
			packages[importPath] = pkg
		}
		pkg.files = append(pkg.files, file)
		files = append(files, agentSecretsSourceFile{file, rel, pkg})
	})
	if err != nil {
		return nil, err
	}

	var importSource agentSecretsSourceImporter
	importSource = func(path string) (*types.Package, error) {
		pkg := packages[path]
		if pkg == nil {
			outside := types.NewPackage(path, filepath.Base(path))
			outside.MarkComplete()
			return outside, nil
		}
		if pkg.checking {
			return nil, fmt.Errorf("import cycle through %s", path)
		}
		if pkg.info.Uses == nil {
			pkg.checking = true
			pkg.info = types.Info{
				Defs:       map[*ast.Ident]types.Object{},
				Uses:       map[*ast.Ident]types.Object{},
				Scopes:     map[ast.Node]*types.Scope{},
				Selections: map[*ast.SelectorExpr]*types.Selection{},
			}
			// Missing types from outside packages must not stop checking the remaining bindings.
			config := types.Config{Importer: importSource, Error: func(error) {}}
			_ = types.NewChecker(&config, fset, pkg.pkg, &pkg.info).Files(pkg.files)
			pkg.checking = false
		}
		return pkg.pkg, nil
	}
	for _, path := range slices.Sorted(maps.Keys(packages)) {
		_, _ = importSource(path)
	}

	// Track the declaration of each callback parameter and of each scoped function it may go to.
	callbacks := map[types.Object]bool{}
	callbackNames := map[*ast.File]map[string]bool{}
	functions := map[types.Object]*ast.FieldList{}
	for _, src := range files {
		for node := range ast.Preorder(src.file) {
			var params *ast.FieldList
			switch n := node.(type) {
			case *ast.FuncDecl:
				params = n.Type.Params
				if obj := src.pkg.info.Defs[n.Name]; obj != nil && n.Body != nil {
					functions[obj] = params
				}
			case *ast.FuncLit:
				params = n.Type.Params
			default:
				continue
			}
			for _, field := range params.List {
				if !agentSecretsGetterType(field.Type) {
					continue
				}
				if callbackNames[src.file] == nil {
					callbackNames[src.file] = map[string]bool{}
				}
				for _, name := range field.Names {
					callbackNames[src.file][name.Name] = true
					if obj := src.pkg.info.Defs[name]; obj != nil {
						callbacks[obj] = true
					}
				}
			}
		}
	}

	names := map[string]bool{}
	seen := map[agentSecretsWholeEnvSite]bool{}
	var problems []error
	for _, src := range files {
		report := func(node ast.Node, problem string) {
			line := fset.PositionFor(node.Pos(), false).Line
			problems = append(problems, fmt.Errorf("%s:%d: %s", src.path, line, problem))
		}
		envImports := map[string]string{}
		for _, spec := range src.file.Imports {
			path, _ := strconv.Unquote(spec.Path.Value)
			if path != "os" && path != "syscall" && packages[path] == nil {
				continue
			}
			for name := range importNames(src.file, path) {
				switch name {
				case ".":
					report(spec, "dot import of "+path+" obscures environment reads")
				case "_":
				default:
					envImports[name] = path
				}
			}
		}
		ast.PreorderStack(src.file, nil, func(node ast.Node, ancestors []ast.Node) bool {
			expr, ok := node.(ast.Expr)
			if !ok {
				return true
			}
			use, parent := agentSecretsExprUse(expr, ancestors)
			// A selector is checked as a unit; its two identifier children are not uses on their own.
			if _, selector := parent.(*ast.SelectorExpr); selector {
				if _, bare := expr.(*ast.Ident); bare {
					return true
				}
			}
			var reader string
			key := 0
			switch e := expr.(type) {
			case *ast.SelectorExpr:
				reader = src.readerSelector(e, ancestors, envImports)
			case *ast.Ident:
				if src.pkg.info.Defs[e] != nil {
					return true
				}
				obj := src.binding(e, ancestors)
				if callbacks[obj] || (obj == nil && callbackNames[src.file][e.Name]) {
					reader = e.Name
				} else if fn, ok := obj.(*types.Func); ok && fn.Parent() == src.pkg.pkg.Scope() {
					switch {
					case src.pkg.pkg.Path() == agentSecretsModule+"/cmd/cipher" && (fn.Name() == "homeGetenv" || fn.Name() == "clientGetenv"):
						reader = fn.Name()
					case src.pkg.pkg.Path() == agentSecretsModule+"/internal/cipherclient" && fn.Name() == "required":
						reader, key = fn.Name(), 1
					}
				}
			}
			if reader == "" {
				return true
			}

			call, _ := parent.(*ast.CallExpr)
			direct := call != nil && call.Fun == use
			switch reader {
			case "os.Environ", "syscall.Environ", "os.ExpandEnv":
				if direct && reader == "os.Environ" && len(call.Args) == 0 {
					if site, ok := src.wholeEnvSite(call, ancestors); ok && !seen[site] && slices.Contains(exceptions, site) {
						seen[site] = true
						return true
					}
				}
				report(expr, "unexpected whole-environment reader "+reader)
				return true
			}

			if !direct {
				if call == nil || !src.acceptsGetter(call.Fun, slices.Index(call.Args, use), functions) {
					report(expr, reader+" reader passed outside scan scope or used as an untracked function value")
				}
				return true
			}
			if key < len(call.Args) {
				arg := call.Args[key]
				if name, ok := src.envKey(arg, packages); ok {
					names[name] = true
					return true
				}
				if src.forwardsOwnKey(call, arg, reader, ancestors) {
					return true
				}
			}
			report(expr, reader+": unresolved environment name; use a string literal or a string constant from a scanned package")
			return true
		})
	}
	for _, site := range exceptions {
		if !seen[site] {
			problems = append(problems, site.staleError())
		}
	}
	return slices.Sorted(maps.Keys(names)), errors.Join(problems...)
}

type agentSecretsSourceImporter func(string) (*types.Package, error)

func (f agentSecretsSourceImporter) Import(path string) (*types.Package, error) { return f(path) }

type agentSecretsSourcePackage struct {
	pkg      *types.Package
	files    []*ast.File
	info     types.Info
	checking bool
}

type agentSecretsSourceFile struct {
	file *ast.File
	path string
	pkg  *agentSecretsSourcePackage
}

// binding also looks in the enclosing scopes when an incomplete outside type stopped go/types
// before it recorded this use. It never falls back to a package-level name past a local binding.
func (f agentSecretsSourceFile) binding(id *ast.Ident, ancestors []ast.Node) types.Object {
	info := &f.pkg.info
	if obj := info.Uses[id]; obj != nil {
		return obj
	}
	for i := len(ancestors) - 1; i >= 0; i-- {
		node := ancestors[i]
		switch n := node.(type) {
		case *ast.FuncDecl:
			node = n.Type
		case *ast.FuncLit:
			node = n.Type
		}
		if scope := info.Scopes[node]; scope != nil {
			_, obj := scope.LookupParent(id.Name, id.Pos())
			return obj
		}
	}
	return nil
}

// Only a resolved use can select a constant or prove that a function value stays in scope.
// The lexical fallback in binding is for finding candidates, not allowing them.
func (f agentSecretsSourceFile) object(expr ast.Expr) types.Object {
	switch e := ast.Unparen(expr).(type) {
	case *ast.Ident:
		return f.pkg.info.Uses[e]
	case *ast.SelectorExpr:
		return f.pkg.info.Uses[e.Sel]
	}
	return nil
}

func (f agentSecretsSourceFile) readerSelector(e *ast.SelectorExpr, ancestors []ast.Node, imports map[string]string) string {
	id, ok := e.X.(*ast.Ident)
	if !ok {
		return ""
	}
	path := imports[id.Name]
	obj := f.binding(id, ancestors)
	if pkg, ok := obj.(*types.PkgName); ok {
		path = pkg.Imported().Path()
	} else if obj != nil {
		return "" // A local value shadows the imported package name.
	}
	switch symbol := path + "." + e.Sel.Name; symbol {
	case "os.Getenv", "os.LookupEnv", "syscall.Getenv", "os.Environ", "syscall.Environ", "os.ExpandEnv":
		return symbol
	}
	return ""
}

func (f agentSecretsSourceFile) envKey(expr ast.Expr, packages map[string]*agentSecretsSourcePackage) (string, bool) {
	if lit, ok := ast.Unparen(expr).(*ast.BasicLit); ok && lit.Kind == token.STRING {
		value, err := strconv.Unquote(lit.Value)
		return value, err == nil
	}
	if obj, ok := f.object(expr).(*types.Const); ok && obj.Pkg() != nil &&
		packages[obj.Pkg().Path()] != nil && obj.Val().Kind() == constant.String {
		return constant.StringVal(obj.Val()), true
	}
	return "", false
}

func agentSecretsExprUse(expr ast.Expr, ancestors []ast.Node) (ast.Expr, ast.Node) {
	for i := len(ancestors) - 1; i >= 0; i-- {
		if paren, ok := ancestors[i].(*ast.ParenExpr); ok && paren.X == expr {
			expr = paren
		} else {
			return expr, ancestors[i]
		}
	}
	return expr, nil
}

func agentSecretsEnclosingFunc(ancestors []ast.Node) *ast.FuncDecl {
	for _, ancestor := range slices.Backward(ancestors) {
		switch n := ancestor.(type) {
		case *ast.FuncLit:
			return nil // An anonymous function cannot use an enclosing declaration's exception.
		case *ast.FuncDecl:
			return n
		}
	}
	return nil
}

func (f agentSecretsSourceFile) wholeEnvSite(call *ast.CallExpr, ancestors []ast.Node) (agentSecretsWholeEnvSite, bool) {
	fn := agentSecretsEnclosingFunc(ancestors)
	if fn == nil {
		return agentSecretsWholeEnvSite{}, false
	}
	site := agentSecretsWholeEnvSite{file: f.path, function: fn.Name.Name}
	if fn.Recv != nil {
		if len(fn.Recv.List) != 1 {
			return agentSecretsWholeEnvSite{}, false
		}
		receiver, ok := ast.Unparen(fn.Recv.List[0].Type).(*ast.Ident)
		if !ok {
			return agentSecretsWholeEnvSite{}, false
		}
		site.receiver = receiver.Name
	}
	use, parent := agentSecretsExprUse(call, ancestors[:slices.Index(ancestors, ast.Node(call))])
	switch outer := parent.(type) {
	case *ast.CallExpr:
		site.arg = slices.Index(outer.Args, use)
		if site.arg >= 0 {
			site.recipient = f.callLabel(outer.Fun, ancestors)
			return site, site.recipient != ""
		}
	case *ast.AssignStmt:
		if outer.Tok != token.DEFINE || len(outer.Lhs) != 1 || len(outer.Rhs) != 1 || outer.Rhs[0] != use {
			break
		}
		if name, ok := outer.Lhs[0].(*ast.Ident); ok && name.Name != "_" {
			site.variable = name.Name
			return site, true
		}
	}
	return agentSecretsWholeEnvSite{}, false
}

func (f agentSecretsSourceFile) callLabel(expr ast.Expr, ancestors []ast.Node) string {
	switch e := ast.Unparen(expr).(type) {
	case *ast.Ident:
		if fn, ok := f.object(e).(*types.Func); ok && fn.Parent() == f.pkg.pkg.Scope() {
			return e.Name
		}
	case *ast.SelectorExpr:
		if id, ok := e.X.(*ast.Ident); ok {
			if pkg, ok := f.binding(id, ancestors).(*types.PkgName); ok {
				return pkg.Imported().Path() + "." + e.Sel.Name
			}
		}
	}
	return ""
}

func agentSecretsGetterType(expr ast.Expr) bool {
	fn, ok := ast.Unparen(expr).(*ast.FuncType)
	if !ok {
		return false
	}
	singleString := func(fields *ast.FieldList) bool {
		if fields.NumFields() != 1 {
			return false
		}
		id, ok := ast.Unparen(fields.List[0].Type).(*ast.Ident)
		return ok && id.Name == "string"
	}
	return singleString(fn.Params) && singleString(fn.Results)
}

func (f agentSecretsSourceFile) acceptsGetter(target ast.Expr, slot int, functions map[types.Object]*ast.FieldList) bool {
	expr := ast.Unparen(target)
	switch e := expr.(type) {
	case *ast.IndexExpr:
		expr = ast.Unparen(e.X)
	case *ast.IndexListExpr:
		expr = ast.Unparen(e.X)
	}
	var params *ast.FieldList
	if literal, ok := expr.(*ast.FuncLit); ok {
		params = literal.Type.Params
	} else {
		params = functions[f.object(expr)]
		if sel, ok := expr.(*ast.SelectorExpr); ok {
			if selection := f.pkg.info.Selections[sel]; selection != nil && selection.Kind() == types.MethodExpr {
				slot-- // A method expression takes its receiver as the first argument.
			}
		}
	}
	field, _ := agentSecretsParameter(params, slot)
	return field != nil && agentSecretsGetterType(field.Type)
}

func agentSecretsParameter(params *ast.FieldList, index int) (*ast.Field, *ast.Ident) {
	if params == nil || index < 0 {
		return nil, nil
	}
	for _, field := range params.List {
		if len(field.Names) == 0 {
			if index == 0 {
				return field, nil
			}
			index--
			continue
		}
		if index < len(field.Names) {
			return field, field.Names[index]
		}
		index -= len(field.Names)
	}
	return nil, nil
}

// These wrappers forward a parameter at their first statement, before it can be replaced.
// The caller contributes the name. Other reads in those functions must resolve as usual.
func (f agentSecretsSourceFile) forwardsOwnKey(call *ast.CallExpr, arg ast.Expr, reader string, ancestors []ast.Node) bool {
	fn := agentSecretsEnclosingFunc(ancestors)
	if fn == nil || fn.Recv != nil || fn.Body == nil || len(fn.Body.List) == 0 {
		return false
	}
	stmt := fn.Body.List[0]
	slot := 0
	switch {
	case f.path == "cmd/cipher/config.go" && fn.Name.Name == "homeGetenv" && reader == "os.Getenv":
	case f.path == "cmd/cipher/config.go" && fn.Name.Name == "clientGetenv" && reader == "os.Getenv":
		branch, ok := stmt.(*ast.IfStmt)
		if !ok {
			return false
		}
		stmt = branch.Init
	case f.path == "internal/cipherclient/environment.go" && fn.Name.Name == "required":
		_, name := agentSecretsParameter(fn.Type.Params, 0)
		if name == nil || f.pkg.info.Defs[name] == nil || f.object(call.Fun) != f.pkg.info.Defs[name] {
			return false
		}
		slot = 1
	default:
		return false
	}
	assign, ok := stmt.(*ast.AssignStmt)
	if !ok || assign.Tok != token.DEFINE || len(assign.Rhs) != 1 {
		return false
	}
	assigned := ast.Unparen(assign.Rhs[0])
	if slot == 1 {
		trim, ok := assigned.(*ast.CallExpr)
		if !ok || f.callLabel(trim.Fun, ancestors) != "strings.TrimSpace" || len(trim.Args) != 1 {
			return false
		}
		assigned = ast.Unparen(trim.Args[0])
	}
	_, param := agentSecretsParameter(fn.Type.Params, slot)
	return assigned == call && len(call.Args) == 1 && param != nil &&
		f.pkg.info.Defs[param] != nil && f.object(arg) == f.pkg.info.Defs[param]
}
