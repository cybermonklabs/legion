package textcheck

//ci:reads packages/envoy/**/*.go !**/*_test.go TestTheAgentSecretsClientEnvironmentReadsAreListed parses the non-test Go files of the module packages that go list -deps ./cmd/cipher names
//ci:reads packages/pi-legion/scripts/skill-scenarios/testdata/agent-secrets-env-reads.txt TestTheAgentSecretsClientEnvironmentReadsAreListed compares exactly the names listed in this fixture

import (
	"errors"
	"fmt"
	"go/ast"
	"go/constant"
	"go/printer"
	"go/token"
	"go/types"
	"maps"
	"os"
	"os/exec"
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

func TestTheAgentSecretsClientEnvironmentReadsAreListed(t *testing.T) {
	t.Parallel()
	probe := "cmd/cipher/probe.go"
	const callProbe = `package main
import "os"
func use(...[]string) {}
`
	const dynamicProbe = `package main
import "os"
func diagnosticKeys() []string { return nil }
func probe() {
`
	const diagnosticLoop = `	for _, name := range diagnosticKeys() {
		if os.Getenv(name) != "" && name != "" {}
	}
`
	callException := []agentSecretsEnvReadSite{{file: probe, function: "probe", recipient: "use", arg: 0}}
	assignmentException := []agentSecretsEnvReadSite{{file: probe, function: "probe", variable: "environ"}}
	dynamicException := []agentSecretsEnvReadSite{{
		file: probe, function: "probe", rangeValue: "name", rangeExpr: "diagnosticKeys()",
	}}
	staleCall := probe + ": stale os.Environ exception for probe (use argument 0)"
	const unexpected = "unexpected whole-environment reader os.Environ"
	for _, row := range []struct {
		name       string
		source     string
		files      map[string]string
		deps       []string
		listed     []string
		exceptions []agentSecretsEnvReadSite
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
			name: "dependency scope follows a module package imported through another",
			source: `package main
import "` + agentSecretsModule + `/internal/outer"
func probe() string { return outer.Read() }
`,
			files: map[string]string{
				"internal/outer/env.go": `package outer
import "` + agentSecretsModule + `/internal/inner"
func Read() string { return inner.Read() }
`,
				"internal/inner/env.go": `package inner
import "os"
func Read() string { return os.Getenv("TRANSITIVE_NAME") }
`,
				"internal/inner/env_test.go": `package inner
import "os"
func ignored() string { return os.Getenv("TEST_NAME") }
`,
				"internal/unrelated/env.go": `package unrelated
import "os"
func Read() []string { return os.Environ() }
`,
			},
			deps:   []string{"internal/inner", "internal/outer"},
			listed: []string{"TRANSITIVE_NAME"},
		},
		{
			name: "dependency constant from another module package resolves",
			source: `package main
import "os"
import keys "` + agentSecretsModule + `/internal/envkeys"
func probe() string { return os.Getenv(keys.Name) }
`,
			files:  map[string]string{"internal/envkeys/key.go": "package envkeys\nconst Name = \"IMPORTED_\" + \"NAME\"\n"},
			deps:   []string{"internal/envkeys"},
			listed: []string{"IMPORTED_NAME"},
		},
		{
			name: "forwarded names propagate through multiple levels and a variadic range",
			source: `package main
import "os"
func read(name string) string { return os.Getenv(name) }
func first(names ...string) string {
	for _, name := range names {
		if value := read(name); value != "" { return value }
	}
	return ""
}
func pass(names ...string) string { return first(names...) }
const last = "LAST"
func probe() string {
	keys := []string{"LINKED"}
	return pass("FIRST", last) + pass(keys...)
}
`,
			listed: []string{"FIRST", "LAST", "LINKED"},
		},
		{
			name: "forwarded unknown argument fails at its call site",
			source: `package main
import "os"
func read(name string) string { return os.Getenv(name) }
func pass(name string) string { return read(name) }
func probe() string {
	return pass(os.Getenv("SOURCE_KEY"))
}
`,
			want: []string{probe + ":6: pass: unresolved environment name"},
		},
		{
			name: "inline and local literal slice ranges contribute each name",
			source: `package main
import "os"
const second = "SECOND"
func probe() {
	for _, key := range []string{"FIRST", second} { os.Getenv(key) }
	keys := []string{"LOCAL"}
	for _, key := range keys { os.Getenv(key) }
}
`,
			listed: []string{"FIRST", "LOCAL", "SECOND"},
		},
		{
			name: "package-level literal slice range contributes each name",
			source: `package main
import "os"
const second = "SECOND"
var keys = []string{"FIRST", second}
func probe() {
	_ = append([]string{}, keys...)
	for _, key := range keys { os.Getenv(key) }
}
`,
			listed: []string{"FIRST", "SECOND"},
		},
		{
			name: "mutable literal slice used as a copy destination fails",
			source: `package main
import "os"
func probe() {
	keys := []string{"OLD_NAME"}
	copy(keys, []string{"NEW_NAME"})
	for _, key := range keys { os.Getenv(key) }
}
`,
			listed: []string{"OLD_NAME"},
			want:   []string{probe + ":6: os.Getenv: unresolved environment name"},
		},
		{
			name: "mutable literal slice used as a clear destination fails",
			source: `package main
import "os"
func probe() {
	keys := []string{"OLD_NAME"}
	clear(keys)
	for _, key := range keys { os.Getenv(key) }
}
`,
			listed: []string{"OLD_NAME"},
			want:   []string{probe + ":6: os.Getenv: unresolved environment name"},
		},
		{
			name: "an aliased package slice written through a slice view fails",
			source: `package main
import "os"
var keys = []string{"OLD_NAME"}
func probe() {
	rewrite()
	for _, key := range keys { os.Getenv(key) }
}
`,
			files: map[string]string{"cmd/cipher/rewrite.go": `package main
func rewrite() {
	view := keys[:]
	view[0] = "NEW_NAME"
}
`},
			listed: []string{"OLD_NAME"},
			want:   []string{probe + ":6: os.Getenv: unresolved environment name"},
		},
		{
			name: "a slice escaped to an untracked function fails",
			source: `package main
import "os"
import "sort"
func probe() {
	keys := []string{"OLD_NAME"}
	sort.Strings(keys)
	for _, key := range keys { os.Getenv(key) }
}
`,
			listed: []string{"OLD_NAME"},
			want:   []string{probe + ":7: os.Getenv: unresolved environment name"},
		},
		{
			name: "mutable literal slice forwarded to a tracked writer fails in its caller",
			source: `package main
import "os"
func rewrite(keys []string) { keys[0] = "NEW_NAME" }
func pass(keys ...string) { rewrite(keys) }
func probe() {
	keys := []string{"OLD_NAME"}
	pass(keys...)
	for _, key := range keys { os.Getenv(key) }
}
`,
			listed: []string{"OLD_NAME"},
			want:   []string{probe + ":8: os.Getenv: unresolved environment name"},
		},
		{
			name: "dependency reader passed as a function value outside module",
			source: `package main
import "` + agentSecretsModule + `/internal/outer"
func probe() { outer.Read() }
`,
			files: map[string]string{"internal/outer/env.go": `package outer
import "os"
import "reflect"
func forward(name string) string { return os.Getenv(name) }
func Read() { reflect.ValueOf(forward) }
`},
			deps: []string{"internal/outer"},
			want: []string{"internal/outer/env.go:5: forward reader passed outside scan scope"},
		},
		{
			name: "dependency whole-environment reader without an exception",
			source: `package main
import "` + agentSecretsModule + `/internal/outer"
func probe() []string { return outer.Read() }
`,
			files: map[string]string{"internal/outer/env.go": `package outer
import "os"
func Read() []string { return os.Environ() }
`},
			deps: []string{"internal/outer"},
			want: []string{"internal/outer/env.go:3: " + unexpected},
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
			name:   "a diagnostic loop's dynamic read requires its own exception",
			source: dynamicProbe + diagnosticLoop + "}\n",
			want:   []string{probe + ":6: os.Getenv: unresolved environment name"},
		},
		{
			name:       "the exact diagnostic loop may read its dynamic key",
			source:     dynamicProbe + diagnosticLoop + "}\n",
			exceptions: dynamicException,
		},
		{
			name:       "a second diagnostic loop cannot reuse the exception",
			source:     dynamicProbe + diagnosticLoop + diagnosticLoop + "}\n",
			exceptions: dynamicException,
			want:       []string{probe + ":9: os.Getenv: unresolved environment name"},
		},
		{
			name:       "a different range expression leaves the dynamic exception stale",
			source:     dynamicProbe + strings.Replace(diagnosticLoop, "diagnosticKeys()", "append(diagnosticKeys(), \"KEY\")", 1) + "}\n",
			exceptions: dynamicException,
			want: []string{
				probe + ":6: os.Getenv: unresolved environment name",
				probe + ": stale dynamic os.Getenv exception for probe (range diagnosticKeys())",
			},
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
			plant(probe, row.source)
			plant("internal/cipherclient/names.go", "package cipherclient\n\nconst SharedKey = \"SHARED_\" + \"NAME\"\n")
			for path, source := range row.files {
				plant(path, source)
			}
			plant("inventory.txt", agentSecretsInventoryText(row.listed))
			listing := agentSecretsModule + "/cmd/cipher\n" + agentSecretsModule + "/internal/cipherclient\n"
			for _, dep := range row.deps {
				listing += agentSecretsModule + "/" + dep + "\n"
			}
			err := checkAgentSecretsEnvReads(root, filepath.Join(root, "inventory.txt"), listing, row.exceptions)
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
		const root = "../.."
		form := `{{with .Module}}{{if and .Main (eq .Path "` + agentSecretsModule + `")}}{{$.ImportPath}}{{end}}{{end}}`
		list := exec.CommandContext(t.Context(), "go", "list", "-deps", "-f", form, "./cmd/cipher")
		list.Dir = root
		out, err := list.Output()
		if err != nil {
			var exit *exec.ExitError
			if errors.As(err, &exit) {
				t.Fatalf("go list -deps ./cmd/cipher: %v\n%s", err, exit.Stderr)
			}
			t.Fatalf("go list -deps ./cmd/cipher: %v", err)
		}
		inventory := "../../../pi-legion/scripts/skill-scenarios/testdata/agent-secrets-env-reads.txt"
		if err := checkAgentSecretsEnvReads(root, inventory, string(out), agentSecretsEnvReadExceptions); err != nil {
			t.Fatal(err)
		}
	})
}

type agentSecretsEnvReadSite struct {
	file, function, receiver string
	// A direct argument to recipient, or the sole value in variable's short declaration.
	recipient string
	arg       int // Zero-based.
	variable  string
	// A dynamic os.Getenv key is allowed only in the named diagnostic loop.
	rangeValue, rangeExpr string
}

var agentSecretsEnvReadExceptions = []agentSecretsEnvReadSite{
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
	// Run gcloud without a lent access token.
	{file: "internal/cipher/secretstore/gcp/gcloud.go", function: "gcloudEnv", recipient: "slices.DeleteFunc", arg: 0},
	// Give the curl probe only the environment curlEnviron permits.
	{file: "tlstimeout/record.go", function: "probeCurl", recipient: "curlEnviron", arg: 0},
	// Report SDK diagnostic names, never their values. awsAddressesSet accounts for the literal names.
	{file: "internal/cipher/secretstore/aws/failure.go", function: "awsSettingsNamed", rangeValue: "name",
		rangeExpr: "append(awsVariableName.FindAllString(err.Error(), -1), awsAddressSettings...)"},
}

func (site agentSecretsEnvReadSite) staleError() error {
	function := site.function
	if site.receiver != "" {
		function = site.receiver + "." + function
	}
	const stale = "%s: stale os.Environ exception for %s "
	const advice = "; remove it or review the moved read"
	if site.rangeExpr != "" {
		return fmt.Errorf("%s: stale dynamic os.Getenv exception for %s (range %s)"+advice, site.file, function, site.rangeExpr)
	}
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

func checkAgentSecretsEnvReads(root, inventory, listing string, exceptions []agentSecretsEnvReadSite) error {
	got, err := scanAgentSecretsEnvReads(root, listing, exceptions)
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

// Check bindings against source in the listed module packages. Outside imports supply package
// names, not declarations; the AST walk still sees candidates that go/types cannot check.
func scanAgentSecretsEnvReads(root, listing string, exceptions []agentSecretsEnvReadSite) ([]string, error) {
	var roots []string
	for _, path := range strings.Fields(listing) {
		if path == agentSecretsModule {
			roots = append(roots, filepath.Clean(root))
		} else if dir, ok := strings.CutPrefix(path, agentSecretsModule+"/"); ok {
			roots = append(roots, filepath.Join(root, filepath.FromSlash(dir)))
		}
	}
	if !slices.Contains(roots, filepath.Join(root, "cmd/cipher")) {
		return nil, errors.New("go list -deps ./cmd/cipher did not list the command in " + agentSecretsModule)
	}
	slices.Sort(roots)
	packages := map[string]*agentSecretsSourcePackage{}
	var files []agentSecretsSourceFile
	var fset *token.FileSet
	_, err := goFiles(roots, true, func(at string, file *ast.File, fileset *token.FileSet) {
		fset = fileset
		// goFiles can only return paths below root.
		rel, _ := filepath.Rel(filepath.Clean(root), at)
		rel = filepath.ToSlash(rel)
		importPath := agentSecretsModule
		if dir := filepath.Dir(rel); dir != "." {
			importPath += "/" + filepath.ToSlash(dir)
		}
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
				Types:      map[ast.Expr]types.TypeAndValue{},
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

	callbacks := map[types.Object]bool{}
	callbackNames := map[*ast.File]map[string]bool{}
	functions := map[types.Object]*ast.FieldList{}
	exported := map[*ast.FieldList]bool{}
	keys := agentSecretsKeyInputs{
		parameters:   map[types.Object]agentSecretsKeyParameter{},
		ranges:       map[types.Object]agentSecretsSourceExpr{},
		literals:     map[types.Object]agentSecretsSourceExpr{},
		changed:      map[types.Object]bool{},
		sliceFormals: map[agentSecretsKeySlot]types.Object{},
		sliceCallers: map[types.Object][]types.Object{},
	}
	for _, src := range files {
		for node := range ast.Preorder(src.file) {
			keys.collect(src, node)
			var params *ast.FieldList
			switch n := node.(type) {
			case *ast.FuncDecl:
				if n.Body == nil {
					continue
				}
				params = n.Type.Params
				if obj := src.pkg.info.Defs[n.Name]; obj != nil {
					functions[obj] = params
				}
				if n.Name.IsExported() && src.pkg.pkg.Name() != "main" {
					exported[params] = true
				}
			case *ast.FuncLit:
				params = n.Type.Params
			default:
				continue
			}
			slot := 0
			for _, field := range params.List {
				if len(field.Names) == 0 {
					slot++
				}
				getter := src.getterType(field.Type)
				for _, name := range field.Names {
					obj := src.pkg.info.Defs[name]
					if getter {
						if callbackNames[src.file] == nil {
							callbackNames[src.file] = map[string]bool{}
						}
						callbackNames[src.file][name.Name] = true
						if obj != nil {
							callbacks[obj] = true
						}
					}
					if obj != nil {
						key := agentSecretsKeyParameter{agentSecretsKeySlot: agentSecretsKeySlot{params, slot}}
						switch {
						case types.Identical(obj.Type(), types.Typ[types.String]):
							keys.parameters[obj] = key
						case agentSecretsStringSlice(obj.Type()):
							_, key.variadic = field.Type.(*ast.Ellipsis)
							key.slice = true
							keys.parameters[obj] = key
							keys.sliceFormals[key.agentSecretsKeySlot] = obj
						}
					}
					slot++
				}
			}
		}
	}

	names := map[string]bool{}
	seen := make(map[agentSecretsEnvReadSite]bool, len(exceptions))
	var problems []error
	for _, site := range exceptions {
		if _, exists := seen[site]; exists {
			problems = append(problems, fmt.Errorf("%s: duplicate environment-read exception for %s", site.file, site.function))
		}
		seen[site] = false
	}
	takeException := func(site agentSecretsEnvReadSite) bool {
		if matched, approved := seen[site]; !approved || matched {
			return false
		}
		seen[site] = true
		return true
	}
	report := func(src agentSecretsSourceFile, node ast.Node, problem string) {
		line := fset.PositionFor(node.Pos(), false).Line
		problems = append(problems, fmt.Errorf("%s:%d: %s", src.path, line, problem))
	}
	var directReaders []agentSecretsReadUse
	functionUses := map[*ast.FieldList][]agentSecretsReadUse{}
	for _, src := range files {
		envImports := map[string]string{}
		for _, spec := range src.file.Imports {
			path, _ := strconv.Unquote(spec.Path.Value)
			if path != "os" && path != "syscall" && packages[path] == nil {
				continue
			}
			for name := range importNames(src.file, path) {
				switch name {
				case ".":
					report(src, spec, "dot import of "+path+" obscures environment reads")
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
			selector, _ := parent.(*ast.SelectorExpr)
			var reader, label string
			var params *ast.FieldList
			var obj types.Object
			switch e := expr.(type) {
			case *ast.SelectorExpr:
				label = e.Sel.Name
				reader = src.readerSelector(e, ancestors, envImports)
				obj = src.object(e)
				if obj == nil {
					// An unchecked outside call can leave even a qualified function argument
					// unbound. Look it up to report an escape, not to approve one.
					if id, ok := e.X.(*ast.Ident); ok {
						if name, ok := src.binding(id, ancestors).(*types.PkgName); ok {
							obj = name.Imported().Scope().Lookup(e.Sel.Name)
						}
					}
				}
				params = functions[obj]
			case *ast.Ident:
				if src.pkg.info.Defs[e] != nil || (selector != nil && selector.Sel == e) {
					return true
				}
				obj = src.binding(e, ancestors)
				// A selector is checked as a unit for readers, but its receiver may be a slice.
				if selector == nil {
					label = e.Name
					params = functions[obj]
					if callbacks[obj] || (obj == nil && callbackNames[src.file][e.Name]) {
						reader = e.Name
					}
				}
			case *ast.FuncLit:
				label, params = "function literal", e.Type.Params
			}
			if _, variable := obj.(*types.Var); variable {
				keys.collectSliceUse(src, obj, use, parent, ancestors, functions)
			}
			if reader == "" && params == nil {
				return true
			}
			if params != nil {
				// A generic reader may have explicit type arguments between it and its call.
				switch index := parent.(type) {
				case *ast.IndexExpr:
					if index.X == use {
						use, parent = agentSecretsExprUse(index, ancestors[:slices.Index(ancestors, ast.Node(index))])
					}
				case *ast.IndexListExpr:
					if index.X == use {
						use, parent = agentSecretsExprUse(index, ancestors[:slices.Index(ancestors, ast.Node(index))])
					}
				}
			}
			call, _ := parent.(*ast.CallExpr)
			site := agentSecretsReadUse{src: src, expr: expr, use: use, call: call, label: label}
			if params != nil {
				site.offset = src.methodExprOffset(expr)
				functionUses[params] = append(functionUses[params], site)
				return true
			}

			switch reader {
			case "os.Environ", "syscall.Environ", "os.ExpandEnv":
				if site.direct() && reader == "os.Environ" && len(call.Args) == 0 {
					if exception, ok := src.wholeEnvSite(call, ancestors); ok && takeException(exception) {
						return true
					}
				}
				report(src, expr, "unexpected whole-environment reader "+reader)
				return true
			}
			if site.direct() && reader == "os.Getenv" && len(call.Args) == 1 {
				if exception, ok := src.dynamicKeySite(call, ancestors); ok && takeException(exception) {
					return true
				}
			}
			site.label = reader
			directReaders = append(directReaders, site)
			return true
		})
	}

	keys.propagateSliceChanges()

	// Start with primitive and callback reads. When one reads a formal parameter, visit each
	// caller for that slot. Each new forwarding slot joins the worklist once, even in cycles.
	pending := []agentSecretsKeyParameter{}
	forwarded := map[agentSecretsKeyParameter]bool{}
	takeKey := func(site agentSecretsReadUse, arg ast.Expr, all bool) {
		found, parameter, ok := keys.resolve(agentSecretsSourceExpr{site.src, arg}, all, packages)
		if ok && parameter.params == nil {
			for _, name := range found {
				names[name] = true
			}
			return
		}
		// Exported library helpers can have callers outside the cipher closure. An uncalled
		// private function provides no call site at which to account for its dynamic read.
		if ok && (exported[parameter.params] || len(functionUses[parameter.params]) != 0) {
			if !forwarded[parameter] {
				forwarded[parameter] = true
				pending = append(pending, parameter)
			}
			return
		}
		report(site.src, site.expr, site.label+": unresolved environment name; use a string literal or a string constant from a scanned package")
	}
	handoffs := map[ast.Expr]bool{}
	follow := func(site agentSecretsReadUse, key agentSecretsKeyParameter) {
		if !site.direct() {
			if !handoffs[site.expr] {
				handoffs[site.expr] = true
				if site.call == nil || !site.src.acceptsGetter(site.call.Fun, slices.Index(site.call.Args, site.use), functions) {
					report(site.src, site.expr, site.label+" reader passed outside scan scope or used as an untracked function value")
				}
			}
			return
		}
		slot := key.slot + site.offset
		args := site.call.Args
		if key.variadic && !site.call.Ellipsis.IsValid() && slot <= len(args) {
			for _, arg := range args[slot:] {
				takeKey(site, arg, false)
			}
		} else if slot < len(args) {
			takeKey(site, args[slot], key.slice)
		} else {
			takeKey(site, nil, key.slice)
		}
	}
	for _, site := range directReaders {
		follow(site, agentSecretsKeyParameter{})
	}
	for i := 0; i < len(pending); i++ {
		key := pending[i]
		for _, site := range functionUses[key.params] {
			follow(site, key)
		}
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

type agentSecretsReadUse struct {
	src       agentSecretsSourceFile
	expr, use ast.Expr // Parenthesized or instantiated uses can enclose the reader expression.
	call      *ast.CallExpr
	label     string
	offset    int // One for a method expression with an explicit receiver argument.
}

func (site agentSecretsReadUse) direct() bool {
	return site.call != nil && site.call.Fun == site.use
}

type agentSecretsKeySlot struct {
	params *ast.FieldList
	slot   int
}

type agentSecretsKeyParameter struct {
	agentSecretsKeySlot
	slice, variadic bool
}

type agentSecretsSourceExpr struct {
	src  agentSecretsSourceFile
	expr ast.Expr
}

type agentSecretsKeyInputs struct {
	parameters   map[types.Object]agentSecretsKeyParameter
	ranges       map[types.Object]agentSecretsSourceExpr // Value variable to the slice it ranges over.
	literals     map[types.Object]agentSecretsSourceExpr // Variable to its literal slice initializer.
	changed      map[types.Object]bool
	sliceFormals map[agentSecretsKeySlot]types.Object
	sliceCallers map[types.Object][]types.Object // Formal slice to the slice bindings passed into it.
}

func agentSecretsStringSlice(typ types.Type) bool {
	if typ == nil {
		return false
	}
	slice, ok := typ.Underlying().(*types.Slice)
	return ok && types.Identical(slice.Elem(), types.Typ[types.String])
}

func (k agentSecretsKeyInputs) collect(src agentSecretsSourceFile, node ast.Node) {
	addLiteral := func(name *ast.Ident, expr ast.Expr) {
		if obj := src.pkg.info.Defs[name]; obj != nil {
			if lit, ok := ast.Unparen(expr).(*ast.CompositeLit); ok && agentSecretsStringSlice(src.pkg.info.TypeOf(lit)) {
				k.literals[obj] = agentSecretsSourceExpr{src, lit}
			}
		}
	}
	markChanged := func(expr ast.Expr) {
		if expr == nil {
			return
		}
		if index, ok := ast.Unparen(expr).(*ast.IndexExpr); ok {
			expr = index.X
		}
		if obj := src.object(expr); obj != nil {
			k.changed[obj] = true
		}
	}
	switch n := node.(type) {
	case *ast.RangeStmt:
		if n.Tok == token.DEFINE {
			if value, ok := n.Value.(*ast.Ident); ok {
				if obj := src.pkg.info.Defs[value]; obj != nil {
					k.ranges[obj] = agentSecretsSourceExpr{src, n.X}
				}
			}
		} else {
			markChanged(n.Key)
			markChanged(n.Value)
		}
	case *ast.ValueSpec:
		if len(n.Names) == len(n.Values) {
			for i, name := range n.Names {
				addLiteral(name, n.Values[i])
			}
		}
	case *ast.AssignStmt:
		for i, lhs := range n.Lhs {
			if name, ok := lhs.(*ast.Ident); ok && n.Tok == token.DEFINE && src.pkg.info.Defs[name] != nil {
				if len(n.Lhs) == len(n.Rhs) {
					addLiteral(name, n.Rhs[i])
				}
			} else {
				markChanged(lhs)
			}
		}
	case *ast.IncDecStmt:
		markChanged(n.X)
	case *ast.UnaryExpr:
		if n.Op == token.AND {
			markChanged(n.X)
		}
	}
}

// A slice binding is usable only if every use is read-only or forwards to a checked formal.
// Assigning it to an alias, taking a slice view, or passing it outside scan scope is not proof.
func (k agentSecretsKeyInputs) collectSliceUse(src agentSecretsSourceFile, obj types.Object, use ast.Expr, parent ast.Node, ancestors []ast.Node, functions map[types.Object]*ast.FieldList) {
	if k.changed[obj] {
		return
	}
	if _, literal := k.literals[obj]; !literal && !k.parameters[obj].slice {
		return
	}
	switch n := parent.(type) {
	case *ast.RangeStmt:
		if n.X == use {
			return
		}
	case *ast.IndexExpr:
		// A string element does not alias the slice. collect already checks writes
		// and address-taking through a bound index expression.
		if n.X == use && src.object(use) == obj {
			return
		}
	case *ast.CallExpr:
		slot := slices.Index(n.Args, use)
		if slot < 0 {
			break
		}
		if id, ok := ast.Unparen(n.Fun).(*ast.Ident); ok {
			if builtin, ok := src.binding(id, ancestors).(*types.Builtin); ok {
				switch builtin.Name() {
				case "len", "cap":
					return
				case "append":
					if slot > 0 && n.Ellipsis.IsValid() {
						return // The expanded source is read, not written.
					}
				case "copy":
					if slot == 1 {
						return
					}
				}
			}
		}
		params, offset := src.callParameters(n.Fun, functions)
		formal := k.sliceFormals[agentSecretsKeySlot{params, slot - offset}]
		if formal != nil && (!k.parameters[formal].variadic || n.Ellipsis.IsValid()) {
			k.sliceCallers[formal] = append(k.sliceCallers[formal], obj)
			return
		}
	}
	k.changed[obj] = true
}

// A formal that can be written or escape invalidates slices passed into it, even through cycles.
func (k agentSecretsKeyInputs) propagateSliceChanges() {
	var pending []types.Object
	for formal := range k.sliceCallers {
		if k.changed[formal] {
			pending = append(pending, formal)
		}
	}
	for i := 0; i < len(pending); i++ {
		for _, caller := range k.sliceCallers[pending[i]] {
			if !k.changed[caller] {
				k.changed[caller] = true
				pending = append(pending, caller)
			}
		}
	}
}

// A key is a literal or constant, a formal parameter, or a value ranged over a string slice.
// A slice is a literal (possibly held in a variable) or a formal slice or variadic parameter.
func (k agentSecretsKeyInputs) resolve(input agentSecretsSourceExpr, all bool, packages map[string]*agentSecretsSourcePackage) ([]string, agentSecretsKeyParameter, bool) {
	if input.expr == nil {
		return nil, agentSecretsKeyParameter{}, false
	}
	if !all {
		if name, ok := input.src.envKey(input.expr, packages); ok {
			return []string{name}, agentSecretsKeyParameter{}, true
		}
		obj := input.src.object(input.expr)
		if !k.changed[obj] {
			if source, ok := k.ranges[obj]; ok {
				input, all = source, true
			}
		}
	}
	obj := input.src.object(input.expr)
	if k.changed[obj] {
		return nil, agentSecretsKeyParameter{}, false
	}
	if parameter, ok := k.parameters[obj]; ok && parameter.slice == all {
		return nil, parameter, true
	}
	if all {
		if source, ok := k.literals[obj]; ok {
			input = source
		}
		if lit, ok := ast.Unparen(input.expr).(*ast.CompositeLit); ok && agentSecretsStringSlice(input.src.pkg.info.TypeOf(lit)) {
			names := make([]string, 0, len(lit.Elts))
			for _, expr := range lit.Elts {
				name, ok := input.src.envKey(expr, packages)
				if !ok {
					return nil, agentSecretsKeyParameter{}, false
				}
				names = append(names, name)
			}
			return names, agentSecretsKeyParameter{}, true
		}
	}
	return nil, agentSecretsKeyParameter{}, false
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

func (f agentSecretsSourceFile) wholeEnvSite(call *ast.CallExpr, ancestors []ast.Node) (agentSecretsEnvReadSite, bool) {
	fn := agentSecretsEnclosingFunc(ancestors)
	if fn == nil {
		return agentSecretsEnvReadSite{}, false
	}
	site := agentSecretsEnvReadSite{file: f.path, function: fn.Name.Name}
	if fn.Recv != nil {
		if len(fn.Recv.List) != 1 {
			return agentSecretsEnvReadSite{}, false
		}
		receiver, ok := ast.Unparen(fn.Recv.List[0].Type).(*ast.Ident)
		if !ok {
			return agentSecretsEnvReadSite{}, false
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
	return agentSecretsEnvReadSite{}, false
}

// Only the first condition in the diagnostic range may read its loop value as a key.
// The exception also keys the exact range expression, so it cannot cover a different source.
func (f agentSecretsSourceFile) dynamicKeySite(call *ast.CallExpr, ancestors []ast.Node) (agentSecretsEnvReadSite, bool) {
	fn := agentSecretsEnclosingFunc(ancestors)
	arg, isIdent := ast.Unparen(call.Args[0]).(*ast.Ident)
	if !isIdent || fn == nil || fn.Recv != nil {
		return agentSecretsEnvReadSite{}, false
	}
	for _, ancestor := range slices.Backward(ancestors) {
		loop, ok := ancestor.(*ast.RangeStmt)
		if !ok {
			continue
		}
		if loop.Tok != token.DEFINE || len(loop.Body.List) == 0 {
			break
		}
		key, keyOK := loop.Key.(*ast.Ident)
		value, valueOK := loop.Value.(*ast.Ident)
		if !keyOK || key.Name != "_" || !valueOK || value.Name != arg.Name {
			break
		}
		branch, ok := loop.Body.List[0].(*ast.IfStmt)
		if !ok || branch.Init != nil {
			break
		}
		condition, ok := ast.Unparen(branch.Cond).(*ast.BinaryExpr)
		if !ok || condition.Op != token.LAND {
			break
		}
		compare, ok := ast.Unparen(condition.X).(*ast.BinaryExpr)
		if !ok || compare.Op != token.NEQ || ast.Unparen(compare.X) != call {
			break
		}
		if lit, ok := ast.Unparen(compare.Y).(*ast.BasicLit); !ok || lit.Value != `""` {
			break
		}
		var expr strings.Builder
		if err := printer.Fprint(&expr, token.NewFileSet(), loop.X); err == nil {
			return agentSecretsEnvReadSite{file: f.path, function: fn.Name.Name, rangeValue: value.Name, rangeExpr: expr.String()}, true
		}
		break
	}
	return agentSecretsEnvReadSite{}, false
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

func (f agentSecretsSourceFile) getterType(expr ast.Expr) bool {
	if typ := f.pkg.info.TypeOf(expr); typ != nil {
		sig, ok := typ.Underlying().(*types.Signature)
		return ok && sig.Params().Len() == 1 && sig.Results().Len() == 1 &&
			types.Identical(sig.Params().At(0).Type(), types.Typ[types.String]) &&
			types.Identical(sig.Results().At(0).Type(), types.Typ[types.String])
	}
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

func (f agentSecretsSourceFile) methodExprOffset(expr ast.Expr) int {
	if sel, ok := ast.Unparen(expr).(*ast.SelectorExpr); ok {
		if selection := f.pkg.info.Selections[sel]; selection != nil && selection.Kind() == types.MethodExpr {
			return 1
		}
	}
	return 0
}

func (f agentSecretsSourceFile) callParameters(target ast.Expr, functions map[types.Object]*ast.FieldList) (*ast.FieldList, int) {
	expr := ast.Unparen(target)
	switch e := expr.(type) {
	case *ast.IndexExpr:
		expr = ast.Unparen(e.X)
	case *ast.IndexListExpr:
		expr = ast.Unparen(e.X)
	}
	if literal, ok := expr.(*ast.FuncLit); ok {
		return literal.Type.Params, 0
	}
	return functions[f.object(expr)], f.methodExprOffset(expr)
}

func (f agentSecretsSourceFile) acceptsGetter(target ast.Expr, slot int, functions map[types.Object]*ast.FieldList) bool {
	params, offset := f.callParameters(target, functions)
	field := agentSecretsParameter(params, slot-offset)
	return field != nil && f.getterType(field.Type)
}

func agentSecretsParameter(params *ast.FieldList, index int) *ast.Field {
	if params == nil || index < 0 {
		return nil
	}
	for _, field := range params.List {
		count := max(1, len(field.Names))
		if index < count {
			return field
		}
		index -= count
	}
	return nil
}
