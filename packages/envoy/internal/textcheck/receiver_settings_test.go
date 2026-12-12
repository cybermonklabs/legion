package textcheck

//ci:reads packages/envoy/**/*.go !**/*_test.go !packages/envoy/**/testdata/** !packages/envoy/infra/** TestTheReceiverRefusesEveryOtherProgramsSetting programReads walks each main package under cmd and every package of the module it imports, testdata and node_modules passed over, and parses each .go file but the test files

import (
	"go/ast"
	"go/token"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/intake/receiver"
)

// receiverProgram is the receiver's own main package, the one program the walk leaves out.
const receiverProgram = "cmd/intake-receiver"

// settingsTables reads, for an environment read whose names no constant at the read gives, the
// names the read reads: a reader that reads a table of its own, or one whose lookup its packages
// hand on to code that reads names of its own choosing, whose names are then every setting name
// those packages hand a call (callConstants). A read the walk finds that neither its constants
// nor this table nor readByHand resolve fails the test, naming it, until it is listed.
var settingsTables = map[string]func(t *testing.T) []string{
	// Dispatch reads its environment in one place, processSettings, over its settings table and
	// its removed settings (TestNoReaderBypassesTheSettingsTable).
	"cmd/dispatch/settings.go os.LookupEnv": dispatchSettings,
	// Every client of the bus hands its connect the lookup (WithEnvironment), which its
	// credential, its SOCKS5 proxy and its refusal of a remote server read.
	"internal/bus/nats.go os.LookupEnv": callConstants("internal/bus", "natscred"),
	// The listener hands its lookup to the bus, to envconf and to its own start steps, and hands
	// its whole environment to the edge's start rule (validateEdgeMode).
	"cmd/listener/main.go os.LookupEnv": callConstants("cmd/listener", "internal/envconf", "internal/bus"),
	"cmd/listener/main.go os.Environ":   callConstants("cmd/listener", "internal/envconf", "internal/bus"),
	// The listener's webhook settings: each provider's required secrets, and the verdict App's
	// name under its current and its former name (envconf.Renamed).
	"internal/webhook/config.go os.Getenv": callConstants("internal/webhook"),
	// The broker reads its configuration through config.Load's getenv (internal/cipher/config).
	"cmd/cipherd/main.go os.Getenv": callConstants("internal/cipher/config"),
	// The Cipher client's settings (AGENT_SECRETS_* and CIPHER_GIT_PLACEHOLDER), which cmd/cipher
	// reads through clientGetenv and homeGetenv, and its helper through loadConfig and install.
	"cmd/cipher/config.go os.Getenv":      callConstants("cmd/cipher", "internal/cipherclient"),
	"cmd/cipher-helper/main.go os.Getenv": callConstants("cmd/cipher-helper", "internal/cipherclient"),
	// The AWS SDK's settings the broker's AWS secret store names where a sign-in or a request
	// fails (awsSettingsNamed, awsAddressSettings).
	"internal/cipher/secretstore/aws/failure.go os.Getenv": callConstants("internal/cipher/secretstore/aws"),
	// The delivery probe hands its lookup to its probe package, which hands it to bus.Dial, and
	// its getenv to its probe package, which hands it to internal/cipherclient (probe.Deps).
	"cmd/envoy-probe/main.go os.LookupEnv": callConstants("cmd/envoy-probe", "cmd/envoy-probe/probe", "internal/bus", "natscred"),
	"cmd/envoy-probe/main.go os.Getenv":    callConstants("cmd/envoy-probe", "cmd/envoy-probe/probe", "internal/cipherclient"),
}

// readByHand is, for an environment read neither its constants nor settingsTables resolve, the
// names it reads, written here by hand from its source, each with why. A read that hands the
// process's whole environment to a child process reads no name of its own.
var readByHand = map[string][]string{
	// gcloudEnv hands gcloud the environment less its access token.
	"internal/cipher/secretstore/gcp/gcloud.go os.Environ": {"CLOUDSDK_AUTH_ACCESS_TOKEN"},
	// probeCurl hands curl the environment curlEnviron keeps.
	"tlstimeout/record.go os.Environ": nil,
	// A managed MCP server is started with the bridge's environment.
	"internal/mcpbridge/server.go os.Environ": nil,
	// agent-secrets hands the command it runs, the program it registers and the sign-in renewer
	// it starts its own environment, and the CI results grant's command the same less its
	// token variables.
	"cmd/cipher/main.go os.Environ":           nil,
	"cmd/cipher/register.go os.Environ":       nil,
	"cmd/cipher/result_grant.go os.Environ":   nil,
	"cmd/cipher/signin_renewer.go os.Environ": nil,
	// ci-report hands each command it calls the environment callEnv keeps.
	"cmd/ci-report/main.go os.Environ": nil,
	// RunChild hands a test binary's own child the test's environment and its added names.
	"internal/testwait/child.go os.Environ": nil,
}

// callConstants is a settingsTables reader of every setting name the packages in dirs, relative to
// packages/envoy, hand a call as a constant argument: the names a lookup those packages are handed
// is called with, and every other such constant, so the list is a superset of what they read.
func callConstants(dirs ...string) func(t *testing.T) []string {
	return func(t *testing.T) []string {
		t.Helper()
		packages := sourcePackages{}
		var names []string
		for _, dir := range dirs {
			pkg, err := packages.read(dir)
			if err != nil {
				t.Fatalf("read %s: %v", dir, err)
			}
			for _, file := range pkg.files {
				ast.Inspect(file.file, func(node ast.Node) bool {
					call, ok := node.(*ast.CallExpr)
					if !ok {
						return true
					}
					for _, arg := range call.Args {
						if name, ok := packages.constant(pkg, file.file, arg); ok && isSettingName(name) && strings.Contains(name, "_") && !strings.HasSuffix(name, "_") {
							names = append(names, name)
						}
					}
					return true
				})
			}
		}
		if len(names) == 0 {
			t.Fatalf("the packages %q hand no call a setting name, so the reader read nothing", dirs)
		}
		return names
	}
}

// notASetting are the names a program reads that are no setting of any Envoy or Dispatch program
// but the platform's own, which every process of a container or a machine is given, each with why:
// a receiver that refused them would never start.
var notASetting = map[string]string{
	"HOME":                    "the user's home directory, which every process has",
	"PATH":                    "the command search path, which every process has",
	"TMPDIR":                  "the directory for temporary files, which every process may have",
	"USER":                    "the user's name, which a login shell sets",
	"APPDATA":                 "Windows' per-user application data directory",
	"XDG_CONFIG_HOME":         "the user's configuration directory (the XDG base directories)",
	"XDG_DATA_HOME":           "the user's data directory (the XDG base directories)",
	"XDG_STATE_HOME":          "the user's state directory (the XDG base directories)",
	"XDG_RUNTIME_DIR":         "the user's runtime directory (the XDG base directories)",
	"KUBERNETES_SERVICE_HOST": "the cluster's API server, which Kubernetes gives every container of a pod",
	"NO_PROXY":                "the hosts a proxy is not used for, which the platform's network may set",
	"SSL_CERT_DIR":            "the directory of trusted CA certificates, which the image may set",
	"GCE_METADATA_HOST":       "Google's metadata server, which Google's platform may name",
	"PORT":                    "the port a platform such as Cloud Run gives a server to listen on",
}

// alsoRefused are the settings the receiver refuses that no program of this module reads: the
// GitHub credentials that other tools take from the environment and the private-name term list
// of Legion's daemon (LEGION_PRIVATE_NAME_RULES_FILE).
var alsoRefused = []string{"GITHUB_TOKEN", "GH_TOKEN", "GH_ENTERPRISE_TOKEN", "GITHUB_ENTERPRISE_TOKEN", "LEGION_PRIVATE_NAME_RULES_FILE"}

// The receiver holds the two webhook secrets alone (R1 of dispatch://INFRA-8421): it refuses to
// start beside a setting of any other Envoy or Dispatch program, a GitHub credential or the
// private-name term list. The test lists each main package under packages/envoy/cmd from the
// directory, so a program added later is walked with no edit here, and for each one but the
// receiver reads the environment names its packages read: the constants handed to os.Getenv and
// os.LookupEnv, and to a function a reader is handed to (envconf's), and the rows of the settings
// table of a reader that reads one (settingsTables). It fails for each such name, and each of
// alsoRefused, that the receiver neither refuses (receiver.RefusesSetting) nor holds on its closed
// list (receiver.Settings), and for each read whose names it cannot resolve, until settingsTables
// or readByHand lists them.
func TestTheReceiverRefusesEveryOtherProgramsSetting(t *testing.T) {
	t.Parallel()
	programs, err := mainPackages(filepath.Join(envoyRoot, "cmd"))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(programs, receiverProgram) {
		t.Fatalf("the walk found no %s among the programs %q", receiverProgram, programs)
	}
	held := map[string]bool{}
	for _, setting := range receiver.Settings() {
		held[setting.Name] = true
	}
	packages := sourcePackages{}
	readers := map[string][]string{}
	for _, program := range programs {
		if program == receiverProgram {
			continue
		}
		reads, unresolved, err := packages.programReads(program)
		if err != nil {
			t.Fatalf("read %s: %v", program, err)
		}
		for _, site := range unresolved {
			names, byHand := readByHand[site]
			if table, ok := settingsTables[site]; ok {
				names, byHand = table(t), true
			}
			if !byHand {
				t.Errorf("%s reads its environment at %s, whose names the walk cannot resolve: list them in settingsTables or readByHand", program, site)
				continue
			}
			reads = append(reads, names...)
		}
		for _, name := range reads {
			readers[name] = append(readers[name], program)
		}
	}
	if len(readers) == 0 {
		t.Fatal("the walk found no setting any program reads, so it held nothing")
	}
	for _, name := range alsoRefused {
		readers[name] = append(readers[name], "(alsoRefused)")
	}
	for _, name := range slices.Sorted(maps.Keys(readers)) {
		if _, platform := notASetting[name]; platform || held[name] || receiver.RefusesSetting(name) {
			continue
		}
		slices.Sort(readers[name])
		t.Errorf("%s, which %s read, is neither refused by the receiver (receiver.RefusesSetting) nor on its closed list (receiver.Settings)",
			name, strings.Join(slices.Compact(readers[name]), ", "))
	}
}

// dispatchSettings is every name Dispatch's processSettings reads: each row of the settings table
// (cmd/dispatch/settings.go, settings), with its _FILE form where the row has one, and each removed
// setting (removedSettings), read from the source.
func dispatchSettings(t *testing.T) []string {
	t.Helper()
	var names []string
	_, err := goFiles([]string{filepath.Join(envoyRoot, "cmd", "dispatch")}, true, func(at string, file *ast.File, _ *token.FileSet) {
		if filepath.Base(at) != "settings.go" {
			return
		}
		for _, decl := range file.Decls {
			general, ok := decl.(*ast.GenDecl)
			if !ok || general.Tok != token.VAR {
				continue
			}
			for _, spec := range general.Specs {
				value, ok := spec.(*ast.ValueSpec)
				if !ok || len(value.Names) != 1 || len(value.Values) != 1 || (value.Names[0].Name != "settings" && value.Names[0].Name != "removedSettings") {
					continue
				}
				table, ok := value.Values[0].(*ast.CompositeLit)
				if !ok {
					continue
				}
				for _, element := range table.Elts {
					row, ok := element.(*ast.CompositeLit)
					if !ok || len(row.Elts) == 0 {
						continue
					}
					name, file := "", false
					for i, field := range row.Elts {
						switch field := field.(type) {
						case *ast.KeyValueExpr:
							key, _ := field.Key.(*ast.Ident)
							switch {
							case key != nil && key.Name == "Name":
								name = stringLiteral(field.Value)
							case key != nil && key.Name == "File":
								ident, _ := field.Value.(*ast.Ident)
								file = ident != nil && ident.Name == "true"
							}
						default:
							if i == 0 {
								name = stringLiteral(field)
							}
						}
					}
					if name == "" {
						t.Fatalf("a row of %s names no setting the test can read: %#v", at, row)
					}
					names = append(names, name)
					if file {
						names = append(names, name+"_FILE")
					}
				}
			}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(names) == 0 {
		t.Fatal("cmd/dispatch/settings.go: the test read no row of the settings table")
	}
	return names
}

// stringLiteral is the value of expr where it is a string literal, and "" otherwise.
func stringLiteral(expr ast.Expr) string {
	literal, ok := expr.(*ast.BasicLit)
	if !ok || literal.Kind != token.STRING {
		return ""
	}
	value, err := strconv.Unquote(literal.Value)
	if err != nil {
		return ""
	}
	return value
}

// mainPackages is the directory, relative to packages/envoy, of each main package under root,
// testdata passed over.
func mainPackages(root string) ([]string, error) {
	found := map[string]bool{}
	_, err := goFiles([]string{root}, false, func(at string, file *ast.File, _ *token.FileSet) {
		if file.Name.Name == "main" {
			relative, _ := filepath.Rel(envoyRoot, filepath.Dir(at))
			found[filepath.ToSlash(relative)] = true
		}
	})
	return slices.Sorted(maps.Keys(found)), err
}

// sourcePackage is one package of the module as the walk reads it: its files, the module's
// packages they import, its constants, the values of its variables, and its functions.
type sourcePackage struct {
	files   []sourceFile
	imports []string
	consts  map[string]constDecl
	vars    map[string]constDecl
	funcs   map[string]*funcDecl
}

// constDecl is one constant's or variable's value and the file that declares it, whose imports
// name the packages the value's selectors reach.
type constDecl struct {
	value ast.Expr
	file  *ast.File
}

// funcDecl is one function of a package, not a method, and the file that declares it.
type funcDecl struct {
	decl *ast.FuncDecl
	file *ast.File
}

// sourceFile is one non-test file of a package.
type sourceFile struct {
	path string
	file *ast.File
}

// sourcePackages are the packages the walk has read, by their directory relative to
// packages/envoy.
type sourcePackages map[string]*sourcePackage

// read is the package in dir, relative to packages/envoy, read once.
func (p sourcePackages) read(dir string) (*sourcePackage, error) {
	if read, ok := p[dir]; ok {
		return read, nil
	}
	read := &sourcePackage{consts: map[string]constDecl{}, vars: map[string]constDecl{}, funcs: map[string]*funcDecl{}}
	imported := map[string]bool{}
	_, err := goFiles([]string{filepath.Join(envoyRoot, filepath.FromSlash(dir))}, true, func(at string, file *ast.File, _ *token.FileSet) {
		read.files = append(read.files, sourceFile{path: at, file: file})
		for _, spec := range file.Imports {
			path, _ := strconv.Unquote(spec.Path.Value)
			if rest, ok := strings.CutPrefix(path, envoyModule+"/"); ok {
				imported[rest] = true
			}
		}
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil {
				read.funcs[fn.Name.Name] = &funcDecl{decl: fn, file: file}
				continue
			}
			general, ok := decl.(*ast.GenDecl)
			if !ok || (general.Tok != token.CONST && general.Tok != token.VAR) {
				continue
			}
			declared := read.consts
			if general.Tok == token.VAR {
				declared = read.vars
			}
			for _, spec := range general.Specs {
				value := spec.(*ast.ValueSpec)
				for i, name := range value.Names {
					if i < len(value.Values) {
						declared[name.Name] = constDecl{value: value.Values[i], file: file}
					}
				}
			}
		}
	})
	if err != nil {
		return nil, err
	}
	read.imports = slices.Sorted(maps.Keys(imported))
	p[dir] = read
	return read, nil
}

// programReads is every environment name the packages of program, the directory of a main
// package, and of the module's packages it imports at any depth, read through a constant, and
// each read whose names no constant gives, as "<path> <package>.<function>" with the path
// relative to packages/envoy.
func (p sourcePackages) programReads(program string) (names, unresolved []string, err error) {
	seen := map[string]bool{program: true}
	queue := []string{program}
	for len(queue) > 0 {
		dir := queue[0]
		queue = queue[1:]
		pkg, err := p.read(dir)
		if err != nil {
			return nil, nil, err
		}
		for _, imported := range pkg.imports {
			if !seen[imported] {
				seen[imported] = true
				queue = append(queue, imported)
			}
		}
		for _, file := range pkg.files {
			fileNames, fileUnresolved := p.fileReads(pkg, file)
			names = append(names, fileNames...)
			unresolved = append(unresolved, fileUnresolved...)
		}
	}
	slices.Sort(unresolved)
	return names, slices.Compact(unresolved), nil
}

// fileReads is each environment name file reads that the walk can resolve: the name a call of
// os.Getenv, os.LookupEnv or syscall.Getenv reads (argNames), and each constant argument of a call
// a reader is handed to as a value, as envconf's functions take os.LookupEnv and the names beside
// it, or each name the function it is handed to reads through it (handedReads). Every other
// reference to an environment reader is a read whose names it cannot resolve.
func (p sourcePackages) fileReads(pkg *sourcePackage, file sourceFile) (names, unresolved []string) {
	readers := map[string]string{}
	for _, importPath := range slices.Sorted(maps.Keys(environmentReaders)) {
		for name := range importNames(file.file, importPath) {
			readers[name] = importPath
		}
	}
	if len(readers) == 0 {
		return nil, nil
	}
	relative, _ := filepath.Rel(envoyRoot, file.path)
	site := func(reader *ast.SelectorExpr) string {
		return filepath.ToSlash(relative) + " " + readers[reader.X.(*ast.Ident).Name] + "." + reader.Sel.Name
	}
	isReader := func(expr ast.Expr) (*ast.SelectorExpr, bool) {
		selector, ok := expr.(*ast.SelectorExpr)
		if !ok {
			return nil, false
		}
		pkgName, ok := selector.X.(*ast.Ident)
		if !ok {
			return nil, false
		}
		importPath, ok := readers[pkgName.Name]
		return selector, ok && slices.Contains(environmentReaders[importPath], selector.Sel.Name)
	}
	resolved := map[*ast.SelectorExpr]bool{}
	for _, decl := range file.file.Decls {
		enclosing, _ := decl.(*ast.FuncDecl)
		ast.Inspect(decl, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			if reader, ok := isReader(call.Fun); ok {
				if (reader.Sel.Name == "Getenv" || reader.Sel.Name == "LookupEnv") && len(call.Args) == 1 {
					if read, ok := p.argNames(pkg, file.file, enclosing, call.Args[0]); ok {
						names = append(names, read...)
						resolved[reader] = true
					}
				}
				return true
			}
			p.handedNames(pkg, file.file, call, isReader, resolved, &names)
			return true
		})
	}
	ast.Inspect(file.file, func(node ast.Node) bool {
		expr, ok := node.(ast.Expr)
		if !ok {
			return true
		}
		if reader, ok := isReader(expr); ok && !resolved[reader] {
			unresolved = append(unresolved, site(reader))
		}
		return true
	})
	return names, unresolved
}

// handedNames adds to names what each reader call is handed as an argument reads: the constants
// beside it, or else what the function it is handed to reads through it, and marks the reader
// resolved where it finds names.
func (p sourcePackages) handedNames(pkg *sourcePackage, file *ast.File, call *ast.CallExpr, isReader func(ast.Expr) (*ast.SelectorExpr, bool), resolved map[*ast.SelectorExpr]bool, names *[]string) {
	var handed []*ast.SelectorExpr
	var beside []string
	for _, arg := range call.Args {
		if reader, ok := isReader(arg); ok {
			handed = append(handed, reader)
		} else if name, ok := p.constant(pkg, file, arg); ok && isSettingName(name) {
			beside = append(beside, name)
		}
	}
	if len(handed) > 0 && len(beside) > 0 {
		*names = append(*names, beside...)
		for _, reader := range handed {
			resolved[reader] = true
		}
		return
	}
	for i, arg := range call.Args {
		reader, ok := isReader(arg)
		if !ok {
			continue
		}
		if read, ok := p.handedReads(pkg, file, call, i, 0); ok {
			*names = append(*names, read...)
			resolved[reader] = true
		}
	}
}

// argNames is each name the argument expr of a read in the function fn of pkg's file reads: a
// constant; or a variable a loop of fn ranges over a list of constants with (constantList); or a
// parameter of fn, which reads each constant its callers in the package hand it (callSiteArgs).
func (p sourcePackages) argNames(pkg *sourcePackage, file *ast.File, fn *ast.FuncDecl, expr ast.Expr) ([]string, bool) {
	if name, ok := p.constant(pkg, file, expr); ok {
		return []string{name}, true
	}
	ident, ok := expr.(*ast.Ident)
	if !ok || fn == nil || fn.Body == nil {
		return nil, false
	}
	var ranged ast.Expr
	ast.Inspect(fn.Body, func(node ast.Node) bool {
		loop, ok := node.(*ast.RangeStmt)
		if ok {
			if value, ok := loop.Value.(*ast.Ident); ok && value.Name == ident.Name {
				ranged = loop.X
			}
		}
		return ranged == nil
	})
	if ranged != nil {
		return p.constantList(pkg, file, fn, ranged)
	}
	if index, variadic, ok := paramIndex(fn, ident.Name); ok && !variadic && fn.Recv == nil {
		return p.callSiteArgs(pkg, fn.Name.Name, index, false)
	}
	return nil, false
}

// constantList is each string of a list of constants: a literal list, a package variable that
// holds one, an append of such lists, a field of each element of a package variable's literal list
// of structs (providers[i].Required), or a variadic parameter of fn, which holds each constant its
// callers in the package hand it.
func (p sourcePackages) constantList(pkg *sourcePackage, file *ast.File, fn *ast.FuncDecl, expr ast.Expr) ([]string, bool) {
	switch expr := expr.(type) {
	case *ast.CompositeLit:
		var list []string
		for _, element := range expr.Elts {
			value, ok := p.constant(pkg, file, element)
			if !ok {
				return nil, false
			}
			list = append(list, value)
		}
		return list, true
	case *ast.Ident:
		if fn != nil && fn.Recv == nil {
			if index, variadic, ok := paramIndex(fn, expr.Name); ok {
				if !variadic {
					return nil, false
				}
				return p.callSiteArgs(pkg, fn.Name.Name, index, true)
			}
		}
		declared, ok := pkg.vars[expr.Name]
		if !ok {
			return nil, false
		}
		return p.constantList(pkg, declared.file, nil, declared.value)
	case *ast.CallExpr:
		if fun, ok := expr.Fun.(*ast.Ident); !ok || fun.Name != "append" {
			return nil, false
		}
		var list []string
		for _, arg := range expr.Args {
			part, ok := p.constantList(pkg, file, fn, arg)
			if !ok {
				return nil, false
			}
			list = append(list, part...)
		}
		return list, true
	case *ast.SelectorExpr:
		index, ok := expr.X.(*ast.IndexExpr)
		if !ok {
			return nil, false
		}
		variable, ok := index.X.(*ast.Ident)
		if !ok {
			return nil, false
		}
		declared, ok := pkg.vars[variable.Name]
		if !ok {
			return nil, false
		}
		elements, ok := declared.value.(*ast.CompositeLit)
		if !ok {
			return nil, false
		}
		var list []string
		for _, element := range elements.Elts {
			fields, ok := element.(*ast.CompositeLit)
			if !ok {
				return nil, false
			}
			for _, field := range fields.Elts {
				pair, ok := field.(*ast.KeyValueExpr)
				if key, isIdent := pair.Key.(*ast.Ident); ok && isIdent && key.Name == expr.Sel.Name {
					part, ok := p.constantList(pkg, declared.file, nil, pair.Value)
					if !ok {
						return nil, false
					}
					list = append(list, part...)
				}
			}
		}
		return list, len(list) > 0
	}
	return nil, false
}

// paramIndex is the position of fn's parameter name, and whether it is variadic.
func paramIndex(fn *ast.FuncDecl, name string) (int, bool, bool) {
	i := 0
	for _, field := range fn.Type.Params.List {
		for _, param := range field.Names {
			if param.Name == name {
				_, variadic := field.Type.(*ast.Ellipsis)
				return i, variadic, true
			}
			i++
		}
		if len(field.Names) == 0 {
			i++
		}
	}
	return 0, false, false
}

// callSiteArgs is each constant pkg's calls of its function name hand it as its index-th argument,
// or each from the index-th on where variadic. It fails where a call hands it anything else, or
// where the package uses the function as a value, whose callers it then cannot see.
func (p sourcePackages) callSiteArgs(pkg *sourcePackage, name string, index int, variadic bool) ([]string, bool) {
	var list []string
	failed := false
	for _, file := range pkg.files {
		called := map[*ast.Ident]bool{}
		ast.Inspect(file.file, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.FuncDecl:
				if node.Name.Name == name && node.Recv == nil {
					called[node.Name] = true
				}
			case *ast.CallExpr:
				fun, ok := node.Fun.(*ast.Ident)
				if !ok || fun.Name != name {
					return true
				}
				called[fun] = true
				args := node.Args
				if index >= len(args) {
					return true
				}
				if !variadic {
					args = args[index : index+1]
				} else {
					args = args[index:]
				}
				for _, arg := range args {
					value, ok := p.constant(pkg, file.file, arg)
					if !ok {
						failed = true
						return false
					}
					list = append(list, value)
				}
			}
			return !failed
		})
		ast.Inspect(file.file, func(node ast.Node) bool {
			if ident, ok := node.(*ast.Ident); ok && ident.Name == name && !called[ident] {
				failed = true
			}
			return !failed
		})
	}
	return list, !failed && len(list) > 0
}

// handedDepth bounds how many functions a reader may be handed down through before the walk gives
// up on its names.
const handedDepth = 4

// handedReads is each name the function call calls reads through the reader it is handed as its
// index-th argument, where that function is one of the module's and uses the parameter only to
// call it with a constant or to hand it on to another such function; false where it does
// anything else with it, or the walk cannot find it.
func (p sourcePackages) handedReads(pkg *sourcePackage, file *ast.File, call *ast.CallExpr, index, depth int) ([]string, bool) {
	if depth > handedDepth {
		return nil, false
	}
	calleePkg, callee := pkg, (*funcDecl)(nil)
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		callee = pkg.funcs[fun.Name]
	case *ast.SelectorExpr:
		qualifier, ok := fun.X.(*ast.Ident)
		if !ok {
			return nil, false
		}
		other := p.imported(file, qualifier.Name)
		if other == nil {
			return nil, false
		}
		calleePkg, callee = other, other.funcs[fun.Sel.Name]
	}
	if callee == nil || callee.decl.Body == nil {
		return nil, false
	}
	param, i := "", 0
	for _, field := range callee.decl.Type.Params.List {
		if _, variadic := field.Type.(*ast.Ellipsis); variadic {
			return nil, false
		}
		count := max(len(field.Names), 1)
		if index < i+count {
			if len(field.Names) > 0 {
				param = field.Names[index-i].Name
			}
			break
		}
		i += count
	}
	if param == "" || param == "_" {
		return nil, false
	}
	used := map[*ast.Ident]bool{}
	var names []string
	failed := false
	ast.Inspect(callee.decl.Body, func(node ast.Node) bool {
		inner, ok := node.(*ast.CallExpr)
		if !ok || failed {
			return !failed
		}
		if fun, ok := inner.Fun.(*ast.Ident); ok && fun.Name == param {
			used[fun] = true
			name, ok := "", len(inner.Args) == 1
			if ok {
				name, ok = p.constant(calleePkg, callee.file, inner.Args[0])
			}
			if !ok {
				failed = true
				return false
			}
			names = append(names, name)
		}
		var beside []string
		for _, arg := range inner.Args {
			if name, ok := p.constant(calleePkg, callee.file, arg); ok && isSettingName(name) {
				beside = append(beside, name)
			}
		}
		for j, arg := range inner.Args {
			if ident, ok := arg.(*ast.Ident); ok && ident.Name == param {
				used[ident] = true
				read, ok := beside, len(beside) > 0
				if !ok {
					read, ok = p.handedReads(calleePkg, callee.file, inner, j, depth+1)
				}
				if !ok {
					failed = true
					return false
				}
				names = append(names, read...)
			}
		}
		return true
	})
	ast.Inspect(callee.decl.Body, func(node ast.Node) bool {
		if ident, ok := node.(*ast.Ident); ok && ident.Name == param && !used[ident] {
			failed = true
		}
		return !failed
	})
	return names, !failed && len(names) > 0
}

// imported is the module's package file imports under name, or nil.
func (p sourcePackages) imported(file *ast.File, name string) *sourcePackage {
	for _, spec := range file.Imports {
		path, _ := strconv.Unquote(spec.Path.Value)
		rest, inModule := strings.CutPrefix(path, envoyModule+"/")
		if !inModule {
			continue
		}
		local := filepath.Base(rest)
		if spec.Name != nil {
			local = spec.Name.Name
		}
		if local != name {
			continue
		}
		other, err := p.read(rest)
		if err != nil {
			return nil
		}
		return other
	}
	return nil
}

// isSettingName reports whether value reads as an environment variable's name: upper case letters,
// digits and underscores, beginning with a letter.
func isSettingName(value string) bool {
	if value == "" || value[0] < 'A' || value[0] > 'Z' {
		return false
	}
	return strings.Trim(value, "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_") == ""
}

// constant is the string value of expr in pkg's file where it is a constant expression: a
// string literal, a constant of pkg or of a package of the module the file imports, or a sum of
// them.
func (p sourcePackages) constant(pkg *sourcePackage, file *ast.File, expr ast.Expr) (string, bool) {
	switch expr := expr.(type) {
	case *ast.BasicLit:
		value := stringLiteral(expr)
		return value, value != ""
	case *ast.ParenExpr:
		return p.constant(pkg, file, expr.X)
	case *ast.BinaryExpr:
		if expr.Op != token.ADD {
			return "", false
		}
		left, ok := p.constant(pkg, file, expr.X)
		if !ok {
			return "", false
		}
		right, ok := p.constant(pkg, file, expr.Y)
		return left + right, ok
	case *ast.Ident:
		declared, ok := pkg.consts[expr.Name]
		if !ok {
			return "", false
		}
		return p.constant(pkg, declared.file, declared.value)
	case *ast.SelectorExpr:
		qualifier, ok := expr.X.(*ast.Ident)
		if !ok {
			return "", false
		}
		other := p.imported(file, qualifier.Name)
		if other == nil {
			return "", false
		}
		declared, ok := other.consts[expr.Sel.Name]
		if !ok {
			return "", false
		}
		return p.constant(other, declared.file, declared.value)
	}
	return "", false
}
