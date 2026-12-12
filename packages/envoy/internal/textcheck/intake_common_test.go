package textcheck

//ci:reads packages/envoy/cmd/intake-receiver/**/*.go !**/*_test.go !**/testdata/** TestIntakeProgramsLogOnlyThroughSlog, TestIntakePackagesDeclareNoSharedBootOrHealthType and TestIntakeProgramsCallTheSharedBoot parse every production file through goFiles
//ci:reads packages/envoy/cmd/intake-processor/**/*.go !**/*_test.go !**/testdata/** TestIntakeProgramsLogOnlyThroughSlog, TestIntakePackagesDeclareNoSharedBootOrHealthType and TestIntakeProgramsCallTheSharedBoot parse every production file through goFiles
//ci:reads packages/envoy/internal/intake/**/*.go !**/*_test.go !**/testdata/** TestIntakeProgramsLogOnlyThroughSlog, TestIntakePackagesDeclareNoSharedBootOrHealthType and TestIntakeProgramsCallTheSharedBoot parse every production file through goFiles
//ci:reads packages/envoy/**/*.go !**/*_test.go !**/testdata/** !packages/envoy/infra/** TestIntakeProgramsCallTheSharedBoot follows module imports to find calls that reach internal/bus and resolves setting constants with sourcePackages

import (
	"fmt"
	"go/ast"
	"go/token"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const bootImport = envoyModule + "/internal/serviceboot"

var intakePrograms = []struct {
	command, service string
	ports            []string
	limit            time.Duration
}{
	{"cmd/intake-receiver", "receiver", []string{"ENVOY_INTAKE_LISTEN", "ENVOY_INTAKE_METRICS_LISTEN"}, 13 * time.Second},
	{"cmd/intake-processor", "processor", []string{"ENVOY_INTAKE_ADMIN_LISTEN", "ENVOY_INTAKE_METRICS_LISTEN"}, 30 * time.Second},
}

func intakeSources(t *testing.T) []sourceFile {
	t.Helper()
	var files []sourceFile
	roots := []string{filepath.Join(envoyRoot, "cmd/intake-receiver"), filepath.Join(envoyRoot, "cmd/intake-processor"), filepath.Join(envoyRoot, "internal/intake")}
	n, err := goFiles(roots, false, func(at string, file *ast.File, _ *token.FileSet) {
		files = append(files, sourceFile{path: at, file: file})
	})
	if err != nil {
		t.Fatal(err)
	}
	if n == 0 {
		t.Fatal("the intake walk read no Go source")
	}
	return files
}

// packageSelector resolves import aliases as well as the usual package name. Dot imports are
// refused separately: they prevent a source inventory from identifying the called package.
func packageSelector(file *ast.File, expr ast.Expr, importPath, name string) bool {
	selector, ok := expr.(*ast.SelectorExpr)
	if !ok || selector.Sel.Name != name {
		return false
	}
	qualifier, ok := selector.X.(*ast.Ident)
	return ok && importNames(file, importPath)[qualifier.Name]
}

func sourceDir(file sourceFile) string {
	relative, _ := filepath.Rel(envoyRoot, filepath.Dir(file.path))
	return filepath.ToSlash(relative)
}

func TestIntakeProgramsLogOnlyThroughSlog(t *testing.T) {
	t.Parallel()
	installed := map[string]bool{}
	for _, file := range intakeSources(t) {
		if len(importNames(file.file, "log")) != 0 {
			t.Errorf("%s imports log; intake logs only through slog", file.path)
		}
		if importNames(file.file, "log/slog")["."] {
			t.Errorf("%s dot-imports log/slog; use a qualified slog call", file.path)
		}
		if file.file.Name.Name != "main" {
			continue
		}
		for _, decl := range file.file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if ok && packageSelector(file.file, call.Fun, "log/slog", "SetDefault") && len(call.Args) == 1 && jsonLogger(file.file, fn, call.Args[0], call.Pos(), 0) {
					installed[sourceDir(file)] = true
				}
				return true
			})
		}
	}
	for _, program := range intakePrograms {
		if !installed[program.command] {
			t.Errorf("%s: missing slog.SetDefault with a logger built from slog.NewJSONHandler", program.command)
		}
	}
}

// jsonLogger follows local assignments, slog.New, and logger/handler attribute wrappers. Merely
// importing slog, or constructing a JSON handler that is never installed, does not satisfy it.
func jsonLogger(file *ast.File, fn *ast.FuncDecl, expr ast.Expr, before token.Pos, depth int) bool {
	if depth > 12 {
		return false
	}
	switch expr := expr.(type) {
	case *ast.ParenExpr:
		return jsonLogger(file, fn, expr.X, before, depth+1)
	case *ast.Ident:
		var value ast.Expr
		var assigned token.Pos
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			if node == nil || node.Pos() >= before {
				return false
			}
			switch node := node.(type) {
			case *ast.AssignStmt:
				for i, lhs := range node.Lhs {
					if name, ok := lhs.(*ast.Ident); ok && name.Name == expr.Name && i < len(node.Rhs) && node.Pos() > assigned {
						value, assigned = node.Rhs[i], node.Pos()
					}
				}
			case *ast.ValueSpec:
				for i, name := range node.Names {
					if name.Name == expr.Name && i < len(node.Values) && node.Pos() > assigned {
						value, assigned = node.Values[i], node.Pos()
					}
				}
			}
			return true
		})
		return value != nil && jsonLogger(file, fn, value, assigned, depth+1)
	case *ast.CallExpr:
		if packageSelector(file, expr.Fun, "log/slog", "NewJSONHandler") {
			return true
		}
		if packageSelector(file, expr.Fun, "log/slog", "New") && len(expr.Args) == 1 {
			return jsonLogger(file, fn, expr.Args[0], before, depth+1)
		}
		if selector, ok := expr.Fun.(*ast.SelectorExpr); ok && slices.Contains([]string{"With", "WithAttrs", "WithGroup"}, selector.Sel.Name) {
			return jsonLogger(file, fn, selector.X, before, depth+1)
		}
	}
	return false
}

func TestIntakePackagesDeclareNoSharedBootOrHealthType(t *testing.T) {
	t.Parallel()
	settings := map[string]bool{}
	for _, file := range intakeSources(t) {
		for _, finding := range privateBootDeclarations(file.file) {
			t.Errorf("%s: %s", file.path, finding)
		}
		for _, decl := range file.file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv != nil || fn.Name.Name != "Settings" {
				continue
			}
			dir := sourceDir(file)
			if dir != "internal/intake/receiver" && dir != "internal/intake/processor" {
				continue
			}
			settings[dir] = true
			if !sharedSettingsResult(file.file, fn) {
				t.Errorf("%s: Settings must return []serviceboot.Setting directly, with no local type or alias", file.path)
			}
		}
	}
	for _, program := range intakePrograms {
		dir := "internal/intake/" + program.service
		if !settings[dir] {
			t.Errorf("%s: missing Settings returning []serviceboot.Setting", dir)
		}
	}
}

func sharedSettingsResult(file *ast.File, fn *ast.FuncDecl) bool {
	if fn.Type.Results == nil || len(fn.Type.Results.List) != 1 {
		return false
	}
	result, ok := fn.Type.Results.List[0].Type.(*ast.ArrayType)
	return ok && result.Len == nil && packageSelector(file, result.Elt, bootImport, "Setting")
}

func privateBootDeclarations(file *ast.File) []string {
	var findings []string
	if len(importNames(file, "os/signal")) != 0 {
		findings = append(findings, "private signal handler: import os/signal; use serviceboot.SignalContext")
	}
	for _, imported := range []string{bootImport, "time", "strconv", "net", "context"} {
		if importNames(file, imported)["."] {
			findings = append(findings, "dot import prevents the shared-boot inventory: "+imported)
		}
	}
	ast.Inspect(file, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.TypeSpec:
			name := strings.ToLower(node.Name.Name)
			if strings.HasSuffix(name, "setting") || settingShape(node.Type) || packageSelector(file, node.Type, bootImport, "Setting") {
				findings = append(findings, "private setting type "+node.Name.Name+"; use serviceboot.Setting")
			}
			if healthShape(node.Type) || packageSelector(file, node.Type, envoyModule+"/listenerwire", "Health") {
				findings = append(findings, "private health type "+node.Name.Name+"; use listenerwire.Health")
			}
		case *ast.FuncDecl:
			lower := strings.ToLower(node.Name.Name)
			if (strings.Contains(lower, "parse") && (strings.Contains(lower, "port") || strings.Contains(lower, "duration"))) || parserSignature(file, node.Type) {
				findings = append(findings, "private port or duration parser "+node.Name.Name+"; use serviceboot")
			}
			if drainSignature(file, node.Type) {
				findings = append(findings, "private drain runner "+node.Name.Name+"; use serviceboot.Run")
			}
		case *ast.CallExpr:
			if packageSelector(file, node.Fun, "time", "ParseDuration") {
				findings = append(findings, "private duration parse; use serviceboot")
			}
		case *ast.SelectorExpr:
			if packageSelector(file, node, "os", "Signal") || packageSelector(file, node, "os", "Interrupt") || packageSelector(file, node, "syscall", "SIGINT") || packageSelector(file, node, "syscall", "SIGTERM") {
				findings = append(findings, "private signal handling; use serviceboot.SignalContext")
			}
		}
		return true
	})
	return findings
}

func structFields(expr ast.Expr) map[string]bool {
	fields := map[string]bool{}
	if structure, ok := expr.(*ast.StructType); ok {
		for _, field := range structure.Fields.List {
			for _, name := range field.Names {
				fields[strings.ToLower(name.Name)] = true
			}
			if field.Tag != nil {
				tag, _ := strconv.Unquote(field.Tag.Value)
				if _, tail, ok := strings.Cut(tag, `json:"`); ok {
					name, _, _ := strings.Cut(tail, `"`)
					name, _, _ = strings.Cut(name, ",")
					fields[name] = true
				}
			}
		}
	}
	return fields
}

func settingShape(expr ast.Expr) bool {
	fields := structFields(expr)
	return fields["name"] && fields["description"] && (fields["default"] || fields["required"] || len(fields) == 2)
}

func healthShape(expr ast.Expr) bool {
	fields := structFields(expr)
	return fields["status"] && (fields["error"] || fields["google"] || fields["oidc"])
}

func parserSignature(file *ast.File, fn *ast.FuncType) bool {
	if fn.Params == nil || fn.Results == nil {
		return false
	}
	text, parsed := false, false
	for _, field := range fn.Params.List {
		if ident, ok := field.Type.(*ast.Ident); ok && ident.Name == "string" {
			text = true
		}
	}
	for _, field := range fn.Results.List {
		if ident, ok := field.Type.(*ast.Ident); ok && ident.Name == "uint16" {
			parsed = true
		}
		parsed = parsed || packageSelector(file, field.Type, "time", "Duration")
	}
	return text && parsed
}

func drainSignature(file *ast.File, fn *ast.FuncType) bool {
	if fn.Params == nil {
		return false
	}
	limit, drain := false, false
	for _, field := range fn.Params.List {
		limit = limit || packageSelector(file, field.Type, "time", "Duration")
		if callback, ok := field.Type.(*ast.FuncType); ok && callback.Params != nil && callback.Results != nil && len(callback.Params.List) == 1 && len(callback.Results.List) == 1 {
			result, ok := callback.Results.List[0].Type.(*ast.Ident)
			drain = drain || (ok && result.Name == "error" && packageSelector(file, callback.Params.List[0].Type, "context", "Context"))
		}
	}
	return limit && drain
}

func TestIntakeProgramsCallTheSharedBoot(t *testing.T) {
	t.Parallel()
	files := intakeSources(t)
	packages := sourcePackages{}
	for _, file := range files {
		pkg, err := packages.read(sourceDir(file))
		if err != nil {
			t.Fatal(err)
		}
		for _, finding := range packages.privatePortParses(pkg, file.file) {
			t.Errorf("%s: %s", file.path, finding)
		}
	}
	for _, program := range intakePrograms {
		t.Run(program.service, func(t *testing.T) {
			main, err := packages.read(program.command)
			if err != nil {
				t.Fatal(err)
			}
			ports := map[string]bool{}
			// Only this program and intake packages in its production import closure can
			// satisfy its calls. A call in the other program or a fixture cannot do so.
			for _, file := range files {
				dir := sourceDir(file)
				if !packages.reachesPackage(program.command, dir, map[string]bool{}) {
					continue
				}
				pkg, err := packages.read(dir)
				if err != nil {
					t.Fatal(err)
				}
				for _, decl := range file.file.Decls {
					fn, _ := decl.(*ast.FuncDecl)
					ast.Inspect(decl, func(node ast.Node) bool {
						call, ok := node.(*ast.CallExpr)
						if ok && packageSelector(file.file, call.Fun, bootImport, "ParsePort") && len(call.Args) == 2 {
							names, _ := packages.argNames(pkg, file.file, fn, call.Args[0])
							for _, name := range names {
								ports[name] = true
							}
						}
						return true
					})
				}
			}
			for _, name := range program.ports {
				if !ports[name] {
					t.Errorf("%s: missing serviceboot.ParsePort naming %s", program.command, name)
				}
			}
			if !packages.signalBeforeBus(main, main.funcs["main"], map[*funcDecl]bool{}) {
				t.Errorf("%s: missing serviceboot.SignalContext before the first call that reaches internal/bus", program.command)
			}
			runs := 0
			for _, file := range main.files {
				ast.Inspect(file.file, func(node ast.Node) bool {
					call, ok := node.(*ast.CallExpr)
					if !ok || !packageSelector(file.file, call.Fun, bootImport, "Run") {
						return true
					}
					runs++
					if len(call.Args) != 3 || !packageSelector(file.file, call.Args[1], envoyModule+"/internal/intake/"+program.service, "DrainLimit") {
						t.Errorf("%s: serviceboot.Run must receive %s.DrainLimit as its drain limit", program.command, program.service)
					}
					return true
				})
			}
			if runs == 0 {
				t.Errorf("%s: missing serviceboot.Run with %s.DrainLimit", program.command, program.service)
			}
			pkg, err := packages.read("internal/intake/" + program.service)
			if err != nil {
				t.Fatal(err)
			}
			limit, exists := pkg.consts["DrainLimit"]
			if !exists || durationConstant(limit.file, limit.value) != program.limit {
				t.Errorf("internal/intake/%s: DrainLimit must be %s (a constant expressed in time.Second)", program.service, program.limit)
			}
		})
	}
}

// reachesPackage reads only module source, never go list or an index. Stop at the target so a
// call into internal/bus is recognized without parsing the bus's dependencies unnecessarily.
func (p sourcePackages) reachesPackage(from, target string, seen map[string]bool) bool {
	if from == target {
		return true
	}
	if seen[from] {
		return false
	}
	seen[from] = true
	pkg, err := p.read(from)
	if err != nil {
		return false
	}
	for _, imported := range pkg.imports {
		if p.reachesPackage(imported, target, seen) {
			return true
		}
	}
	return false
}

// signalBeforeBus follows main-package calls from main in source order. Calls to a module
// package whose import closure includes internal/bus count as boot. Uncalled helper functions
// containing a SignalContext call cannot satisfy the inventory.
func (p sourcePackages) signalBeforeBus(pkg *sourcePackage, fn *funcDecl, seen map[*funcDecl]bool) bool {
	found, bus := p.bootOrder(pkg, fn, seen)
	return found && !bus
}

func (p sourcePackages) bootOrder(pkg *sourcePackage, fn *funcDecl, seen map[*funcDecl]bool) (found, bus bool) {
	if fn == nil || fn.decl.Body == nil || seen[fn] {
		return false, false
	}
	seen[fn] = true
	ast.Inspect(fn.decl.Body, func(node ast.Node) bool {
		if found || bus {
			return false
		}
		if _, closure := node.(*ast.FuncLit); closure {
			return false
		}
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		if packageSelector(fn.file, call.Fun, bootImport, "SignalContext") {
			found = true
			return false
		}
		if name, ok := call.Fun.(*ast.Ident); ok {
			found, bus = p.bootOrder(pkg, pkg.funcs[name.Name], seen)
		} else if selector, ok := call.Fun.(*ast.SelectorExpr); ok {
			if name, ok := selector.X.(*ast.Ident); ok {
				for _, spec := range fn.file.Imports {
					path, _ := strconv.Unquote(spec.Path.Value)
					if importNames(fn.file, path)[name.Name] {
						if dir, ok := strings.CutPrefix(path, envoyModule+"/"); ok {
							bus = p.reachesPackage(dir, "internal/bus", map[string]bool{})
						}
					}
				}
			}
		}
		return !found && !bus
	})
	return found, bus
}

func durationConstant(file *ast.File, expr ast.Expr) time.Duration {
	if expression, ok := expr.(*ast.BinaryExpr); ok && expression.Op == token.MUL {
		if number, ok := expression.X.(*ast.BasicLit); ok && packageSelector(file, expression.Y, "time", "Second") {
			n, _ := strconv.ParseInt(number.Value, 0, 64)
			return time.Duration(n) * time.Second
		}
	}
	return 0
}

// privatePortParses tracks values split by net.SplitHostPort through local assignments and
// function parameters. A numeric parser in a helper called with such a value is still a copy;
// unrelated parsing (hook JSON or a metric's number) is not.
func (p sourcePackages) privatePortParses(pkg *sourcePackage, file *ast.File) []string {
	var findings []string
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		ports := map[string]bool{}
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			assignment, ok := node.(*ast.AssignStmt)
			if ok && len(assignment.Rhs) == 1 && len(assignment.Lhs) >= 2 {
				if call, ok := assignment.Rhs[0].(*ast.CallExpr); ok && packageSelector(file, call.Fun, "net", "SplitHostPort") {
					if port, ok := assignment.Lhs[1].(*ast.Ident); ok {
						ports[port.Name] = true
					}
				}
			}
			return true
		})
		// Propagate simple aliases until no new port variable is found.
		for changed := true; changed; {
			changed = false
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				if assignment, ok := node.(*ast.AssignStmt); ok {
					for i, rhs := range assignment.Rhs {
						value, ok := rhs.(*ast.Ident)
						if !ok || !ports[value.Name] || i >= len(assignment.Lhs) {
							continue
						}
						if name, ok := assignment.Lhs[i].(*ast.Ident); ok && !ports[name.Name] {
							ports[name.Name], changed = true, true
						}
					}
				}
				return true
			})
		}
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok || packageSelector(file, call.Fun, bootImport, "ParsePort") {
				return true
			}
			for i, arg := range call.Args {
				name, ok := arg.(*ast.Ident)
				if !ok || !ports[name.Name] {
					continue
				}
				if (i == 0 && numericParse(file, call.Fun)) || p.helperParsesPort(pkg, file, call.Fun, i, map[*funcDecl]bool{}) {
					findings = append(findings, fmt.Sprintf("%s parses a SplitHostPort port without serviceboot.ParsePort", fn.Name.Name))
				}
			}
			return true
		})
	}
	return findings
}

func numericParse(file *ast.File, expr ast.Expr) bool {
	for _, name := range []string{"Atoi", "ParseInt", "ParseUint", "ParseFloat"} {
		if packageSelector(file, expr, "strconv", name) {
			return true
		}
	}
	return false
}

func (p sourcePackages) calledFunction(pkg *sourcePackage, file *ast.File, expr ast.Expr) (*sourcePackage, *funcDecl) {
	if name, ok := expr.(*ast.Ident); ok {
		return pkg, pkg.funcs[name.Name]
	}
	if selector, ok := expr.(*ast.SelectorExpr); ok {
		if name, ok := selector.X.(*ast.Ident); ok {
			if other := p.imported(file, name.Name); other != nil {
				return other, other.funcs[selector.Sel.Name]
			}
		}
	}
	return nil, nil
}

func (p sourcePackages) helperParsesPort(pkg *sourcePackage, file *ast.File, expr ast.Expr, index int, seen map[*funcDecl]bool) bool {
	pkg, fn := p.calledFunction(pkg, file, expr)
	if fn == nil || fn.decl.Body == nil || seen[fn] {
		return false
	}
	seen[fn] = true
	var params []string
	for _, field := range fn.decl.Type.Params.List {
		for _, param := range field.Names {
			params = append(params, param.Name)
		}
	}
	if index >= len(params) {
		return false
	}
	parsed := false
	ast.Inspect(fn.decl.Body, func(node ast.Node) bool {
		if call, ok := node.(*ast.CallExpr); ok {
			for i, arg := range call.Args {
				if arg, ok := arg.(*ast.Ident); ok && arg.Name == params[index] {
					parsed = parsed || (i == 0 && numericParse(fn.file, call.Fun)) || p.helperParsesPort(pkg, fn.file, call.Fun, i, seen)
				}
			}
		}
		return !parsed
	})
	return parsed
}
