package schemawake

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/internal/astread"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/internal/report"
)

var Analyzer = &analysis.Analyzer{
	Name: "schemawake",
	Doc:  "reports a Wake or Handle call in the non-test files of internal/dispatch/pmdoc/schemanodes other than its one Wake, and a cmd/dispatch whose startup_wakes.go does not call schemanodes.RegisterWake(listenerHub), whose non-test files register a Handle of schemanodes.Channel, or whose non-test files do not build one schemanodes.Installer whose OnSwitch calls CloseDocumentSockets once",
	Run:  run,
}

const (
	schemaPackage = "github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes"
	schemaName    = "schemanodes"
	serverPackage = "github.com/sjawhar/envoy/cmd/dispatch"
	wakeFile      = "startup_wakes.go"
	registerWake  = "RegisterWake"
	sharedHub     = "listenerHub"
	channel       = "Channel"
	installer     = "Installer"
	onSwitch      = "OnSwitch"
	closeSockets  = "CloseDocumentSockets"
)

func run(pass *analysis.Pass) (any, error) {
	switch pass.Pkg.Path() {
	case schemaPackage:
		judgeRegistrations(pass)
	case serverPackage:
		judgeServer(pass)
	}
	return nil, nil
}

func judgeRegistrations(pass *analysis.Pass) {
	var wakes []*ast.CallExpr
	var register ast.Node
	for _, file := range pass.Files {
		if strings.HasSuffix(pass.Fset.File(file.Pos()).Name(), "_test.go") {
			continue
		}
		for _, declaration := range file.Decls {
			if function, ok := declaration.(*ast.FuncDecl); ok && function.Recv == nil && function.Name.Name == registerWake {
				register = function.Name
			}
		}
		ast.Inspect(file, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			selector, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			switch selector.Sel.Name {
			case "Wake":
				wakes = append(wakes, call)
			case "Handle":
				report.Reportf(pass, call.Pos(), "schemanodes makes a Handle registration: a reinstall reads the store, and a Hub.Handle handler runs on the hub's goroutine and must not block, so the package registers one Wake and no Handle")
			}
			return true
		})
	}
	switch {
	case len(wakes) == 0:
		at := token.NoPos
		if register != nil {
			at = register.Pos()
		}
		report.Absence(pass, at, "schemanodes makes no Wake registration, and it makes one (%s): the installer loops on the wake, and a reinstall must not run in a Hub.Handle handler", registerWake)
	case len(wakes) > 1:
		for _, wake := range wakes {
			report.Reportf(pass, wake.Pos(), "schemanodes makes %d Wake registrations, and it makes one (%s), the one the server registers for the schema", len(wakes), registerWake)
		}
	}
}

func judgeServer(pass *analysis.Pass) {
	channelValue := schemaChannel(pass)
	var installers []*ast.CompositeLit
	for _, file := range pass.Files {
		name := filepath.Base(pass.Fset.File(file.Pos()).Name())
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		ast.Inspect(file, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.CallExpr:
				if strings.HasSuffix(astread.CalledName(node.Fun), "Handle") && len(node.Args) > 0 && isSchemaChannel(node.Args[0], channelValue) {
					report.Reportf(pass, node.Pos(), "%s registers the block schema's channel as a notification handler: the reinstall would then run on the hub's goroutine, which must not block; register it through %s.%s", name, schemaName, registerWake)
				}
			case *ast.CompositeLit:
				if isQualified(node.Type, installer) {
					installers = append(installers, node)
				}
			}
			return true
		})
	}
	judgeWakeFile(pass)
	switch {
	case len(installers) == 0:
		report.Absence(pass, token.NoPos, "cmd/dispatch builds no %s.%s, so nothing reinstalls the block schema or closes the document sockets when it moves", schemaName, installer)
	case len(installers) > 1:
		for _, literal := range installers {
			report.Reportf(pass, literal.Pos(), "cmd/dispatch builds %d %s.%s values, and it builds one, which closes the document sockets when the schema it serves moves", len(installers), schemaName, installer)
		}
	default:
		if closing := closesSockets(installers[0]); closing != 1 {
			report.Absence(pass, installers[0].Pos(), "the %s.%s of cmd/dispatch has an %s that calls %s %d times, and it calls it once: a browser admitted on the schema the process no longer serves must connect again",
				schemaName, installer, onSwitch, closeSockets, closing)
		}
	}
}

func judgeWakeFile(pass *analysis.Pass) {
	wakes := astread.FileNamed(pass, wakeFile)
	if wakes == nil {
		report.Absence(pass, token.NoPos, "cmd/dispatch has no %s, the file that registers the block schema's wake", wakeFile)
		return
	}
	registered := false
	ast.Inspect(wakes, func(node ast.Node) bool {
		if call, ok := node.(*ast.CallExpr); ok && isQualified(call.Fun, registerWake) && len(call.Args) == 1 {
			if hub, ok := call.Args[0].(*ast.Ident); ok && hub.Name == sharedHub {
				registered = true
			}
		}
		return !registered
	})
	if !registered {
		report.Absence(pass, wakes.Package, "%s does not register the block schema's channel through %s.%s(%s)", wakeFile, schemaName, registerWake, sharedHub)
	}
}

func closesSockets(literal *ast.CompositeLit) int {
	closing := 0
	for _, element := range literal.Elts {
		field, ok := element.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		if key, ok := field.Key.(*ast.Ident); !ok || key.Name != onSwitch {
			continue
		}
		ast.Inspect(field.Value, func(node ast.Node) bool {
			if call, ok := node.(*ast.CallExpr); ok {
				if selector, ok := call.Fun.(*ast.SelectorExpr); ok && selector.Sel.Name == closeSockets {
					closing++
				}
			}
			return true
		})
	}
	return closing
}

func isQualified(expr ast.Expr, name string) bool {
	selector, ok := expr.(*ast.SelectorExpr)
	if !ok || selector.Sel.Name != name {
		return false
	}
	qualifier, ok := selector.X.(*ast.Ident)
	return ok && qualifier.Name == schemaName
}

func isSchemaChannel(expr ast.Expr, value *string) bool {
	if isQualified(expr, channel) {
		return true
	}
	literal, ok := expr.(*ast.BasicLit)
	if !ok || literal.Kind != token.STRING || value == nil {
		return false
	}
	text, err := strconv.Unquote(literal.Value)
	return err == nil && text == *value
}

func schemaChannel(pass *analysis.Pass) *string {
	for _, imported := range pass.Pkg.Imports() {
		if imported.Path() != schemaPackage {
			continue
		}
		declared, ok := imported.Scope().Lookup(channel).(*types.Const)
		if !ok || declared.Val().Kind() != constant.String {
			return nil
		}
		value := constant.StringVal(declared.Val())
		return &value
	}
	return nil
}
